package writeruns

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/RapidataAI/poseidon-core/gateway/modules/write-runs/runs"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
	"github.com/RapidataAI/poseidon-core/pkg/runspec"
)

// dashboard serves /api/runs, the human side of the write-run loop and the ONLY surface that
// turns a proposal into a grant: approving takes a signed-in person, never an agent.
type dashboard struct {
	decider *runs.Decider
	users   moduleapi.Users
}

// register mounts /api/runs: the audit feed, the catalog, one run and its log, and the approve,
// reject and start decisions.
func (h *dashboard) register(m moduleapi.Router) {
	m.HandleFunc("GET /api/runs", h.list)
	// The literal `capabilities` path is registered alongside the {id} wildcard;
	// ServeMux prefers the literal, and ids are numeric anyway.
	m.HandleFunc("GET /api/runs/capabilities", h.capabilities)
	run := func(method, suffix string, fn func(http.ResponseWriter, *http.Request, int64)) {
		m.HandleFunc(method+" /api/runs/{id}"+suffix, func(w http.ResponseWriter, r *http.Request) {
			id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
			if err != nil || id <= 0 {
				moduleapi.WriteError(w, http.StatusBadRequest, "bad_id", "run id must be a positive integer")
				return
			}
			fn(w, r, id)
		})
	}
	run("GET", "", h.get)
	run("GET", "/log", h.log)
	run("POST", "/approve", h.approve)
	run("POST", "/reject", h.reject)
	run("POST", "/start", h.start)
}

// --- response shapes -----------------------------------------------------

// runResponse is one run as the dashboard renders it. The script is in full and unmodified:
// the review is reading these bytes.
type runResponse struct {
	ID         int64  `json:"id"`
	VesselName string `json:"vesselName"`
	SessionKey string `json:"sessionKey,omitempty"`
	// AuthorID is the session's owner; AuthorEmail and AuthorName show them.
	AuthorID    string `json:"authorId,omitempty"`
	AuthorEmail string `json:"authorEmail,omitempty"`
	AuthorName  string `json:"authorName,omitempty"`
	Slug        string `json:"slug,omitempty"`
	Intent      string `json:"intent"`
	BlastRadius string `json:"blastRadius,omitempty"`
	// Script is present on the single-run read only: the review happens on the detail view, and
	// a feed of 200 full scripts is a slow page.
	Script       string   `json:"script,omitempty"`
	Args         []string `json:"args,omitempty"`
	SHA256       string   `json:"sha256"`
	Capabilities []string `json:"capabilities"`
	// AccessGrants are the provider-owned grants covered by SHA256; AccessGrantViews are their 1:1 rendered views.
	AccessGrants     []runspec.AccessGrant  `json:"accessGrants,omitempty"`
	AccessGrantViews []runs.AccessGrantView `json:"accessGrantViews,omitempty"`
	// AccessGrantsError marks a row whose stored grants failed to decode; the UI disables approval.
	AccessGrantsError bool   `json:"accessGrantsError,omitempty"`
	DryRunOutput      string `json:"dryRunOutput,omitempty"`
	// Warnings (a sourced PVC file, a curl|bash, an eval) are shown NEXT TO the script, not
	// blocking it: only the reviewer can tell a legitimate one from a dangerous one.
	Warnings []string `json:"warnings,omitempty"`
	Status   string   `json:"status"`
	// ProposalExpiresAt is when an undecided run expires; absent once it is decided.
	ProposalExpiresAt *string `json:"proposalExpiresAt,omitempty"`
	ApproverEmail     string  `json:"approverEmail,omitempty"`
	ApprovedAt        *string `json:"approvedAt,omitempty"`
	GrantExpiresAt    *string `json:"grantExpiresAt,omitempty"`
	MaxRuns           int     `json:"maxRuns"`
	RunsUsed          int     `json:"runsUsed"`
	RejectReason      string  `json:"rejectReason,omitempty"`
	TimeoutSeconds    int     `json:"timeoutSeconds"`
	StartedAt         *string `json:"startedAt,omitempty"`
	FinishedAt        *string `json:"finishedAt,omitempty"`
	ExitCode          *int    `json:"exitCode,omitempty"`
	CreatedAt         string  `json:"createdAt"`
	// Runnable says a start would succeed right now — the button's enabled state,
	// computed server-side so the UI never has to reason about TTL arithmetic.
	Runnable bool `json:"runnable"`
	// LineCount lets the feed show review weight at a glance.
	LineCount int `json:"lineCount"`
	// LogPath is where the session-volume copy of the output lives, so a human
	// reading the session can find the same file the agent reads.
	LogPath string `json:"logPath,omitempty"`
	// Replaces is the run this one corrects, on the single-run read only.
	Replaces *replacedRun `json:"replaces,omitempty"`
}

// replacedRun is what a reviewer compares a corrected run with.
type replacedRun struct {
	ID     int64  `json:"id"`
	Status string `json:"status"`
	// SHA256 decides whether script, arguments and grants are the same: a browser rounds large numbers in them.
	SHA256 string `json:"sha256"`
	// ApprovedByYou says the reader approved those bytes; only then may a card open on the difference alone.
	ApprovedByYou bool                  `json:"approvedByYou"`
	Intent        string                `json:"intent"`
	BlastRadius   string                `json:"blastRadius,omitempty"`
	Script        string                `json:"script"`
	Args          []string              `json:"args,omitempty"`
	Capabilities  []string              `json:"capabilities"`
	AccessGrants  []runspec.AccessGrant `json:"accessGrants,omitempty"`
	ExitCode      *int                  `json:"exitCode,omitempty"`
	// Output is the end of what a failed run printed, for its author and admins.
	Output string `json:"output,omitempty"`
}

type runListResponse struct {
	Items []runResponse `json:"items"`
}

type runEventResponse struct {
	Seq      int    `json:"seq"`
	Kind     string `json:"kind"`
	Actor    string `json:"actor,omitempty"`
	Stream   string `json:"stream,omitempty"`
	Body     string `json:"body,omitempty"`
	ExitCode *int   `json:"exitCode,omitempty"`
	At       string `json:"at"`
}

type runLogResponse struct {
	RunID  int64              `json:"runId"`
	Status string             `json:"status"`
	Log    string             `json:"log"`
	Events []runEventResponse `json:"events"`
}

// --- handlers ------------------------------------------------------------

// list serves the audit feed, team-wide by design: every run is visible to the team.
func (h *dashboard) list(w http.ResponseWriter, r *http.Request) {
	limit := 0
	if raw := r.URL.Query().Get("limit"); raw != "" {
		limit, _ = strconv.Atoi(raw)
	}
	var (
		list []*runs.Run
		err  error
	)
	if vessel := r.URL.Query().Get("vessel"); vessel != "" {
		list, err = h.decider.Store().ListForVessel(r.Context(), vessel, limit)
	} else {
		list, err = h.decider.Store().List(r.Context(), limit)
	}
	if err != nil {
		moduleapi.WriteError(w, http.StatusInternalServerError, "internal", "failed to read runs")
		return
	}
	names := ownerNames(r.Context(), h.users, list)
	reg := h.decider.Registry()
	items := make([]runResponse, 0, len(list))
	for _, run := range list {
		items = append(items, toRunResponse(run, false, names, reg))
	}
	moduleapi.WriteJSON(w, runListResponse{Items: items})
}

// capabilities serves the capability catalog, the unprovisioned ones included, so a person sees
// how much of the write set is live in this cluster.
func (h *dashboard) capabilities(w http.ResponseWriter, r *http.Request) {
	moduleapi.WriteJSON(w, map[string]any{
		"capabilities": h.decider.Registry().Catalog(),
		"grantDefaults": map[string]any{
			"maxRuns":        runs.DefaultMaxRuns,
			"ttlMinutes":     int(runs.DefaultGrantTTL.Minutes()),
			"maxRunsCeiling": runs.MaxMaxRuns,
			"ttlCeilingMins": int(runs.MaxGrantTTL.Minutes()),
		},
	})
}

// get serves one run with its full script — the review view.
func (h *dashboard) get(w http.ResponseWriter, r *http.Request, id int64) {
	run, err := h.decider.Store().Get(r.Context(), id)
	if err != nil {
		writeRunStoreError(w, err)
		return
	}
	names := ownerNames(r.Context(), h.users, []*runs.Run{run})
	resp := toRunResponse(run, true, names, h.decider.Registry())
	if run.ReplacesID != 0 {
		resp.Replaces = h.replaced(r, run.ReplacesID)
	}
	moduleapi.WriteJSON(w, resp)
}

// shownOutputTail bounds the output a card quotes.
const shownOutputTail = 1000

func (h *dashboard) replaced(r *http.Request, id int64) *replacedRun {
	ctx, viewer, store := r.Context(), viewerPerson(r).ID, h.decider.Store()
	was, err := store.Get(ctx, id)
	if err != nil {
		slog.WarnContext(ctx, "runs: read the replaced run failed", "run", id, "err", err)
		return nil
	}
	out := &replacedRun{
		ID: was.ID, Status: was.Status, SHA256: was.SHA256, Intent: was.Intent, BlastRadius: was.BlastRadius,
		Script: was.Script, Args: was.Args, Capabilities: was.Capabilities, AccessGrants: was.AccessGrants,
		ApprovedByYou: was.ApprovedAt != nil && was.ApproverID != "" && was.ApproverID == viewer, ExitCode: was.ExitCode,
	}
	if was.Status == runspec.StatusFailed && h.decider.AuthorOrAdmin(ctx, was, viewer) {
		text, err := store.Log(ctx, id, 0)
		if err != nil {
			slog.WarnContext(ctx, "runs: read a failed run's output failed", "run", id, "err", err)
		}
		out.Output = runs.TailOutput(text, shownOutputTail)
	}
	return out
}

// log serves the output, reconstructed from the gateway-side audit trail rather
// than from the pod — so it is readable after the session and its volume are gone.
func (h *dashboard) log(w http.ResponseWriter, r *http.Request, id int64) {
	store := h.decider.Store()
	run, err := store.Get(r.Context(), id)
	if err != nil {
		writeRunStoreError(w, err)
		return
	}
	if !h.decider.AuthorOrAdmin(r.Context(), run, viewerPerson(r).ID) {
		moduleapi.WriteError(w, http.StatusForbidden, "forbidden", "only the run's author and admins can read its output")
		return
	}
	text, err := store.Log(r.Context(), id, 0)
	if err != nil {
		moduleapi.WriteError(w, http.StatusInternalServerError, "internal", "failed to read the run log")
		return
	}
	events, err := store.Events(r.Context(), id, 0)
	if err != nil {
		moduleapi.WriteError(w, http.StatusInternalServerError, "internal", "failed to read the run trail")
		return
	}
	out := make([]runEventResponse, 0, len(events))
	for _, e := range events {
		// The log chunks are already concatenated into Log; the trail view wants
		// the state transitions, which is what makes it an audit record.
		if e.Kind == runspec.EventLog {
			continue
		}
		out = append(out, runEventResponse{
			Seq: e.Seq, Kind: e.Kind, Actor: e.Actor, Stream: e.Stream,
			Body: e.Body, ExitCode: e.ExitCode, At: e.At.UTC().Format(time.RFC3339),
		})
	}
	moduleapi.WriteJSON(w, runLogResponse{RunID: id, Status: run.Status, Log: text, Events: out})
}

// approveRequest is the dashboard's approval body.
type approveRequest struct {
	TTLMinutes   int      `json:"ttlMinutes,omitempty"`
	MaxRuns      int      `json:"maxRuns,omitempty"`
	Capabilities []string `json:"capabilities,omitempty"`
	StartNow     bool     `json:"startNow,omitempty"`
	SHA256       string   `json:"sha256,omitempty"`
}

// approve creates the grant. The signed-in person is the approver of record, never a value from
// the request body.
func (h *dashboard) approve(w http.ResponseWriter, r *http.Request, id int64) {
	var req approveRequest
	if r.Body != nil {
		_ = json.NewDecoder(r.Body).Decode(&req)
	}
	run, derr := h.decider.Approve(r.Context(), id, runs.ApproveRequest{
		Approver:     viewerPerson(r),
		TTLMinutes:   req.TTLMinutes,
		MaxRuns:      req.MaxRuns,
		Capabilities: req.Capabilities,
		StartNow:     req.StartNow,
		SHA256:       req.SHA256,
	})
	if derr != nil {
		// An approval whose immediate start failed returns both a run and an error; surface the
		// error, since the human's next action depends on knowing the start didn't happen.
		moduleapi.WriteHTTPError(w, derr)
		return
	}
	names := ownerNames(r.Context(), h.users, []*runs.Run{run})
	moduleapi.WriteJSON(w, toRunResponse(run, true, names, h.decider.Registry()))
}

type rejectRequest struct {
	Reason string `json:"reason,omitempty"`
}

// reject declines a proposal; the reason reaches the session as a prompt, the agent's only word
// on what was wrong.
func (h *dashboard) reject(w http.ResponseWriter, r *http.Request, id int64) {
	var req rejectRequest
	if r.Body != nil {
		_ = json.NewDecoder(r.Body).Decode(&req)
	}
	run, derr := h.decider.Reject(r.Context(), id, viewerPerson(r), req.Reason)
	if derr != nil {
		moduleapi.WriteHTTPError(w, derr)
		return
	}
	names := ownerNames(r.Context(), h.users, []*runs.Run{run})
	moduleapi.WriteJSON(w, toRunResponse(run, true, names, h.decider.Registry()))
}

// start triggers an already-approved grant from the dashboard — a re-run, or a
// run whose approval didn't use "Approve & run".
func (h *dashboard) start(w http.ResponseWriter, r *http.Request, id int64) {
	run, err := h.decider.Store().Get(r.Context(), id)
	if err != nil {
		writeRunStoreError(w, err)
		return
	}
	viewer := viewerPerson(r)
	if herr := h.decider.CanApproveOrStart(r.Context(), run, viewer.ID); herr != nil {
		moduleapi.WriteHTTPError(w, herr)
		return
	}
	run, derr := h.decider.Start(r.Context(), id, viewer, viewer.Email)
	if derr != nil {
		moduleapi.WriteHTTPError(w, derr)
		return
	}
	names := ownerNames(r.Context(), h.users, []*runs.Run{run})
	moduleapi.WriteJSON(w, toRunResponse(run, true, names, h.decider.Registry()))
}

// --- helpers -------------------------------------------------------------

// ownerNames resolves the display names of the run owners a response names, by id, in one read;
// a failed lookup costs only the labels.
func ownerNames(ctx context.Context, users moduleapi.Users, list []*runs.Run) map[string]string {
	var ids []string
	for _, run := range list {
		if run.AuthorID != "" && !slices.Contains(ids, run.AuthorID) {
			ids = append(ids, run.AuthorID)
		}
	}
	people, err := users.ByID(ctx, ids)
	if err != nil {
		slog.WarnContext(ctx, "runs: resolve owner names failed", "err", err)
		return nil
	}
	names := make(map[string]string, len(people))
	for id, u := range people {
		names[id] = u.Name
	}
	return names
}

// viewerPerson is the signed-in person: the approver of record, never a value from the body.
func viewerPerson(r *http.Request) moduleapi.Person {
	v, _ := moduleapi.ViewerFromContext(r.Context())
	return moduleapi.Person{ID: v.UserID, Email: strings.TrimSpace(v.Email), Name: v.Name}
}

func toRunResponse(run *runs.Run, withScript bool, names map[string]string, reg *runs.Registry) runResponse {
	var views []runs.AccessGrantView
	if reg != nil && len(run.AccessGrants) > 0 {
		views = reg.RenderAccess(run.Refs(reg), run.AccessGrants)
	}
	resp := runResponse{
		ID:                run.ID,
		VesselName:        run.VesselName,
		SessionKey:        run.SessionKey,
		AuthorID:          run.AuthorID,
		AuthorEmail:       run.AuthorEmail,
		AuthorName:        names[run.AuthorID],
		Slug:              run.Slug,
		Intent:            run.Intent,
		BlastRadius:       run.BlastRadius,
		Args:              run.Args,
		SHA256:            run.SHA256,
		AccessGrants:      run.AccessGrants,
		AccessGrantViews:  views,
		AccessGrantsError: run.AccessGrantsErr != nil,
		Capabilities:      run.Capabilities,
		Status:            run.Status,
		ApproverEmail:     run.ApproverEmail,
		MaxRuns:           run.MaxRuns,
		RunsUsed:          run.RunsUsed,
		RejectReason:      run.RejectReason,
		TimeoutSeconds:    run.TimeoutSeconds,
		ExitCode:          run.ExitCode,
		CreatedAt:         run.CreatedAt.UTC().Format(time.RFC3339),
		Runnable:          run.Runnable(time.Now()),
		LineCount:         lineCount(run.Script),
		LogPath:           runspec.LogPath(run.ID),
	}
	if withScript {
		resp.Script = run.Script
		resp.DryRunOutput = run.DryRunOutput
		resp.Warnings = runspec.Warnings(run.Script)
	}
	if run.Status == runspec.StatusProposed {
		expires := run.CreatedAt.Add(runs.ProposalTTL)
		resp.ProposalExpiresAt = rfc3339Ptr(&expires)
	}
	resp.ApprovedAt = rfc3339Ptr(run.ApprovedAt)
	resp.GrantExpiresAt = rfc3339Ptr(run.GrantExpiresAt)
	resp.StartedAt = rfc3339Ptr(run.StartedAt)
	resp.FinishedAt = rfc3339Ptr(run.FinishedAt)
	return resp
}

func rfc3339Ptr(t *time.Time) *string {
	if t == nil {
		return nil
	}
	s := t.UTC().Format(time.RFC3339)
	return &s
}

func lineCount(script string) int {
	if script == "" {
		return 0
	}
	n := 1
	for i := 0; i < len(script); i++ {
		if script[i] == '\n' {
			n++
		}
	}
	return n
}

func writeRunStoreError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, runs.ErrNotFound):
		moduleapi.WriteError(w, http.StatusNotFound, "not_found", "run not found")
	default:
		moduleapi.WriteError(w, http.StatusInternalServerError, "internal", "failed to read the run")
	}
}

// --- session overlay -----------------------------------------------------

// pendingRuns is the Pending overlay a card waits on a human for: the proposals each vessel
// parked, in the list shape. Derived on every read, so a card keeps flagging while its pod sleeps.
func (h *dashboard) pendingRuns() moduleapi.SessionOverlay {
	const key = "pendingRuns"
	return moduleapi.SessionOverlay{
		Keys:        []string{key},
		Pending:     true,
		ReadSummary: moduleapi.NeedsYouWhere(h.waitingRuns),
		Read: func(ctx context.Context, _ moduleapi.Viewer, rows []moduleapi.OverlayRow) ([]map[string]any, error) {
			names := make([]string, 0, len(rows))
			for _, r := range rows {
				if r.Vessel != "" {
					names = append(names, r.Vessel)
				}
			}
			found := h.pendingRunsFor(ctx, names)
			out := make([]map[string]any, len(rows))
			for i, r := range rows {
				out[i] = map[string]any{}
				if x := found[r.Vessel]; len(x) > 0 && r.Vessel != "" {
					out[i][key] = x
				}
			}
			return out, nil
		},
	}
}

// waitingRuns names the vessels with a proposal awaiting a human.
func (h *dashboard) waitingRuns(ctx context.Context, names []string) (map[string]bool, error) {
	pending, err := h.decider.Store().PendingForVessels(ctx, names)
	out := make(map[string]bool, len(pending))
	for name, list := range pending {
		out[name] = len(list) > 0
	}
	return out, err
}

// pendingRunsFor reads the proposals awaiting a human for each vessel, in one batch
// (the list shape, without the script). Best-effort: a failed read costs the highlight.
func (h *dashboard) pendingRunsFor(ctx context.Context, names []string) map[string][]runResponse {
	store := h.decider.Store()
	if len(names) == 0 {
		return nil
	}
	pending, err := store.PendingForVessels(ctx, names)
	if err != nil {
		slog.WarnContext(ctx, "sessions: read pending runs failed", "err", err)
		return nil
	}
	if len(pending) == 0 {
		return nil
	}
	var all []*runs.Run
	for _, list := range pending {
		all = append(all, list...)
	}
	owners := ownerNames(ctx, h.users, all)
	reg := h.decider.Registry()
	out := make(map[string][]runResponse, len(pending))
	for name, list := range pending {
		for _, run := range list {
			out[name] = append(out[name], toRunResponse(run, false, owners, reg))
		}
	}
	return out
}

package writeruns

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/RapidataAI/poseidon-core/gateway/modules/write-runs/runs"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
	"github.com/RapidataAI/poseidon-core/pkg/runspec"
	"github.com/RapidataAI/poseidon-core/pkg/sharedpolicy"
)

// RunHandler is the agent's side of the loop: propose, trigger an approved run, read status. It
// never returns a credential nor approves anything; the handoff is /runner/*, behind another token.
type RunHandler struct {
	Decider *runs.Decider
	// Runners says whether the calling vessel has a runner sidecar to execute what it proposes.
	Runners moduleapi.Runners
}

// callerOf is the vessel the agent token authenticated.
func callerOf(r *http.Request) (moduleapi.Viewer, bool) {
	v, ok := moduleapi.ViewerFromContext(r.Context())
	return v, ok && v.Surface == moduleapi.SurfaceAgent && v.Vessel != ""
}

// ProposeRequest is POST /agent/run/propose. Every field but the script is reviewer-facing:
// the intent, blast radius and dry run are what make a script reviewable in a minute.
type ProposeRequest struct {
	Slug         string   `json:"slug"`
	Intent       string   `json:"intent"`
	Capabilities []string `json:"capabilities"`
	BlastRadius  string   `json:"blastRadius"`
	Script       string   `json:"script"`
	Args         []string `json:"args,omitempty"`
	DryRunOutput string   `json:"dryRunOutput,omitempty"`
	// SessionKey routes the approval card and the run's notices to the chat that
	// actually asked, when the vessel hosts several.
	SessionKey string `json:"sessionKey,omitempty"`
	// TimeoutSeconds is how long the script may print nothing before the runner
	// kills it. Defaults to runspec.DefaultTimeoutSeconds, capped at MaxTimeoutSeconds.
	TimeoutSeconds int `json:"timeoutSeconds,omitempty"`
	// AccessGrants are provider-owned fine-grained access declarations covered by the approval hash.
	AccessGrants []runspec.AccessGrant `json:"accessGrants,omitempty"`
	// Replaces is this chat's own ended run the new one corrects: the reviewer is shown what changed since.
	Replaces int64 `json:"replaces,omitempty"`
}

// ProposeResponse confirms the proposal was parked and echoes the hash the
// approval will be bound to.
type ProposeResponse struct {
	RunID  int64  `json:"runId"`
	SHA256 string `json:"sha256"`
	Status string `json:"status"`
	// Warnings are the advisory findings the reviewer will see, returned so the agent can fix a
	// self-inflicted one (a sourced PVC file, a curl|bash) before a human reviews it.
	Warnings []string `json:"warnings,omitempty"`
	// Capabilities is the normalized, de-duplicated set as stored.
	Capabilities []string `json:"capabilities,omitempty"`
	// AccessGrants are the normalized grants as stored, including propose-time advisory Meta.
	AccessGrants []runspec.AccessGrant `json:"accessGrants,omitempty"`
}

func (h *RunHandler) requireAgent(
	w http.ResponseWriter, r *http.Request, method string,
) (moduleapi.Viewer, bool) {
	if r.Method != method {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return moduleapi.Viewer{}, false
	}
	caller, ok := callerOf(r)
	if !ok {
		http.Error(w, "unauthenticated", http.StatusUnauthorized)
		return moduleapi.Viewer{}, false
	}
	if h.Decider == nil {
		http.Error(w, "the write-run loop is not available in this deployment", http.StatusServiceUnavailable)
		return moduleapi.Viewer{}, false
	}
	return caller, true
}

// requireAgentRun loads runID and enforces vessel ownership so a vessel may only touch its own runs.
func (h *RunHandler) requireAgentRun(
	w http.ResponseWriter, r *http.Request, caller moduleapi.Viewer, runID int64,
) (*runs.Run, bool) {
	run, err := h.Decider.Store().Get(r.Context(), runID)
	if err != nil {
		writeAgentStoreError(w, err)
		return nil, false
	}
	if run.VesselName != caller.Vessel {
		http.Error(w, "this run belongs to another session", http.StatusForbidden)
		return nil, false
	}
	return run, true
}

// HandlePropose implements POST /agent/run/propose. The agent then ends its turn: the decision
// arrives as a fresh turn (the approval prompt), which wakes the pod if it slept.
func (h *RunHandler) HandlePropose(w http.ResponseWriter, r *http.Request) {
	caller, ok := h.requireAgent(w, r, http.MethodPost)
	if !ok {
		return
	}
	// Without a runner the proposal would spend a review and its budget, then time out with no
	// log: refuse here and say how to get one instead.
	runner, err := h.Runners.Enabled(r.Context(), caller.Vessel)
	if err != nil {
		slog.WarnContext(r.Context(), "run propose: reading the session's runner failed", "vessel", caller.Vessel, "err", err)
		http.Error(w, "failed to read the session", http.StatusInternalServerError)
		return
	}
	if !runner {
		http.Error(w, "this session has no write-run sidecar, so an approved script would have nothing to execute it. "+
			"It started while the write-runs module was off; only a new session gets the sidecar. "+
			"Tell the human to start one rather than proposing a script nothing can run", http.StatusServiceUnavailable)
		return
	}

	req, err := decodeProposal(http.MaxBytesReader(w, r.Body, maxProposeBodyBytes))
	if err != nil {
		if _, tooBig := errors.AsType[*http.MaxBytesError](err); tooBig {
			http.Error(w, fmt.Sprintf("proposal body exceeds %d bytes", maxProposeBodyBytes), http.StatusRequestEntityTooLarge)
			return
		}
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}

	if status, msg := checkProposal(&req); status != 0 {
		http.Error(w, msg, status)
		return
	}

	// Structural gates on the script itself, before a human is asked to look.
	if err = runspec.Lint(req.Script, req.Args); err != nil {
		http.Error(w, err.Error(), http.StatusUnprocessableEntity)
		return
	}

	if req.Replaces != 0 && !h.mayReplace(r.Context(), caller, strings.TrimSpace(req.SessionKey), req.Replaces) {
		http.Error(w, fmt.Sprintf("replaces: run %d is not one this chat proposed, or it has not ended", req.Replaces),
			http.StatusUnprocessableEntity)
		return
	}

	refs, err := h.Decider.Registry().ParseCapabilities(req.Capabilities)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	// Refuse an ask this deployment cannot grant, naming what is missing, so a human is never
	// asked to approve something that would then fail at claim time.
	owner := moduleapi.Person{ID: caller.VesselOwnerID, Email: caller.VesselOwnerEmail, Name: caller.VesselOwnerName}
	if err = h.Decider.Registry().ValidateFor(r.Context(), owner, refs); err != nil {
		http.Error(w, err.Error(), http.StatusUnprocessableEntity)
		return
	}
	if herr := h.Decider.RefuseUngranted(r.Context(), owner.ID, runs.Strings(refs)); herr != nil {
		http.Error(w, herr.Message, herr.Status)
		return
	}
	grants, err := h.Decider.Registry().ValidateAccess(r.Context(), owner, refs, req.AccessGrants)
	if _, refused := errors.AsType[*runs.AccessError](err); refused {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if err != nil {
		http.Error(w, err.Error(), http.StatusUnprocessableEntity)
		return
	}
	h.Decider.Registry().Estimate(r.Context(), owner, refs, grants)

	run, err := h.Decider.Propose(r.Context(), runs.Proposal{
		VesselName:     caller.Vessel,
		SessionKey:     strings.TrimSpace(req.SessionKey),
		AuthorID:       caller.VesselOwnerID,
		AuthorEmail:    caller.VesselOwnerEmail,
		Slug:           req.Slug,
		Intent:         req.Intent,
		BlastRadius:    req.BlastRadius,
		Script:         req.Script,
		Args:           req.Args,
		Capabilities:   refs,
		AccessGrants:   grants,
		DryRunOutput:   req.DryRunOutput,
		TimeoutSeconds: req.TimeoutSeconds,
		ReplacesID:     req.Replaces,
	})
	if err != nil {
		slog.WarnContext(r.Context(), "run propose: insert failed", "vessel", caller.Vessel, "err", err)
		http.Error(w, "failed to record the proposal", http.StatusInternalServerError)
		return
	}

	slog.InfoContext(r.Context(), "run proposed", "run", run.ID, "vessel", caller.Vessel,
		"capabilities", strings.Join(run.Capabilities, ","), "sha256", run.SHA256, "lines", strings.Count(run.Script, "\n")+1)

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusAccepted)
	_ = runspec.EncodeNoEscape(w, ProposeResponse{
		RunID:        run.ID,
		SHA256:       run.SHA256,
		Status:       "awaiting-approval",
		Warnings:     runspec.Warnings(run.Script),
		Capabilities: run.Capabilities,
		AccessGrants: run.AccessGrants,
	})
}

// mayReplace reports whether id is a run the same chat proposed for the same owner that ended without succeeding
// and cannot start again.
func (h *RunHandler) mayReplace(ctx context.Context, caller moduleapi.Viewer, sessionKey string, id int64) bool {
	run, err := h.Decider.Store().Get(ctx, id)
	if err != nil || run.VesselName != caller.Vessel || run.SessionKey != sessionKey ||
		run.AuthorID != caller.VesselOwnerID || run.Runnable(time.Now()) {
		return false
	}
	switch run.Status {
	case runspec.StatusFailed, runspec.StatusRejected, runspec.StatusExpired, runspec.StatusWithdrawn:
		return true
	}
	return false
}

const maxProposeBodyBytes = 1 << 20

// decodeProposal reads a proposal body with strict decoding on accessGrants.
func decodeProposal(body io.Reader) (ProposeRequest, error) {
	var req ProposeRequest
	raw, err := io.ReadAll(body)
	if err != nil {
		if _, tooBig := errors.AsType[*http.MaxBytesError](err); tooBig {
			return req, err
		}
		return req, errors.New("invalid JSON body")
	}
	if json.Unmarshal(raw, &req) != nil {
		return req, errors.New("invalid JSON body")
	}
	req.AccessGrants = nil

	var envelope struct {
		AccessGrants json.RawMessage `json:"accessGrants"`
	}
	_ = json.Unmarshal(raw, &envelope)
	rawGrants := bytes.TrimSpace(envelope.AccessGrants)
	if len(rawGrants) > 0 && string(rawGrants) != "null" {
		canonArr, err := runspec.CanonicalJSON(envelope.AccessGrants)
		if err != nil {
			return req, fmt.Errorf("accessGrants: %v", err)
		}
		var wireGrants []map[string]json.RawMessage
		if err := json.Unmarshal(canonArr, &wireGrants); err != nil {
			return req, fmt.Errorf("accessGrants: %v; each row is {\"kind\", \"spec\"}", err)
		}
		grants := make([]runspec.AccessGrant, 0, len(wireGrants))
		for _, row := range wireGrants {
			if row == nil {
				return req, errors.New(`accessGrants: row must be an object {"kind", "spec"}`)
			}
			for k := range row {
				if k != "kind" && k != "spec" {
					return req, fmt.Errorf("accessGrants: unknown field %q; each row is {\"kind\", \"spec\"}", k)
				}
			}
			var kind string
			if rawKind, ok := row["kind"]; ok {
				if err := json.Unmarshal(rawKind, &kind); err != nil {
					return req, fmt.Errorf("accessGrants: kind must be a string: %v", err)
				}
			}
			g, err := runspec.CanonicalizeGrant(runspec.AccessGrant{Kind: kind, Spec: row["spec"]})
			if err != nil {
				return req, fmt.Errorf("accessGrants: %v", err)
			}
			grants = append(grants, g)
		}
		if err := runspec.CheckAccessGrantsSize(grants); err != nil {
			return req, err
		}
		req.AccessGrants = grants
	}
	return req, nil
}

func checkProposal(req *ProposeRequest) (status int, msg string) {
	req.Intent = strings.TrimSpace(req.Intent)
	req.Slug = strings.TrimSpace(req.Slug)
	req.BlastRadius = strings.TrimSpace(req.BlastRadius)
	bad := http.StatusBadRequest
	switch {
	case req.Intent == "":
		return bad, "intent is required: one line saying what this run does, which is the first thing the reviewer reads"
	case len(req.Intent) > runspec.MaxIntentBytes:
		return bad, fmt.Sprintf("intent is %d bytes; the cap is %d", len(req.Intent), runspec.MaxIntentBytes)
	case req.BlastRadius == "":
		return bad, "blastRadius is required: state the rows/messages/objects this affects, with numbers. " +
			"A destructive run that cannot say what it touches is one the reviewer should reject"
	case len(req.BlastRadius) > runspec.MaxBlastRadiusBytes:
		return bad, fmt.Sprintf("blastRadius is %d bytes; the cap is %d", len(req.BlastRadius), runspec.MaxBlastRadiusBytes)
	case len(req.Slug) > runspec.MaxSlugBytes:
		return bad, fmt.Sprintf("slug is %d bytes; the cap is %d", len(req.Slug), runspec.MaxSlugBytes)
	case len(req.DryRunOutput) > runspec.MaxDryRunBytes:
		return bad, fmt.Sprintf("dryRunOutput is %d bytes; the cap is %d — attach the summary, not the whole scan",
			len(req.DryRunOutput), runspec.MaxDryRunBytes)
	case len(req.Capabilities) == 0:
		return bad, `capabilities is required: declare what this run needs, or ["noop"] for a run that writes nothing`
	case len(req.Capabilities) > runspec.MaxCapabilities:
		return bad, fmt.Sprintf("too many capabilities (%d); the cap is %d. "+
			"A run needing more than that is doing several jobs — propose it as several runs",
			len(req.Capabilities), runspec.MaxCapabilities)
	case req.TimeoutSeconds > runspec.MaxTimeoutSeconds:
		return bad, fmt.Sprintf("timeoutSeconds %d exceeds the %d cap. "+
			"It bounds silence, not runtime: print progress more often instead",
			req.TimeoutSeconds, runspec.MaxTimeoutSeconds)
	}
	return 0, ""
}

// StartRequest is POST /agent/run/start — "run it".
type StartRequest struct {
	RunID int64 `json:"runId"`
}

// StartResponse reports the spend against the grant so the agent knows how many
// triggers it has left before the approval has to be renewed.
type StartResponse struct {
	RunID    int64  `json:"runId"`
	Status   string `json:"status"`
	RunsUsed int    `json:"runsUsed"`
	MaxRuns  int    `json:"maxRuns"`
	LogPath  string `json:"logPath,omitempty"`
}

// HandleStart implements POST /agent/run/start. It only triggers a grant a human created, at most
// maxRuns times until its TTL closes, which is why "run it" is safe to take from the model.
func (h *RunHandler) HandleStart(w http.ResponseWriter, r *http.Request) {
	caller, ok := h.requireAgent(w, r, http.MethodPost)
	if !ok {
		return
	}
	var req StartRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "invalid JSON body", http.StatusBadRequest)
		return
	}
	if req.RunID <= 0 {
		http.Error(w, "runId is required", http.StatusBadRequest)
		return
	}
	run, ok := h.requireAgentRun(w, r, caller, req.RunID)
	if !ok {
		return
	}
	// The run executes on its author's credentials: a session reassigned since must not spend them.
	if caller.VesselOwnerID == "" || caller.VesselOwnerID != run.AuthorID {
		http.Error(w, "this session changed owner since the run was approved; propose it again", http.StatusForbidden)
		return
	}

	owner := moduleapi.Person{ID: caller.VesselOwnerID, Email: caller.VesselOwnerEmail, Name: caller.VesselOwnerName}
	started, derr := h.Decider.Start(r.Context(), req.RunID, owner, caller.Vessel)
	if derr != nil {
		writeRunError(w, derr)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(StartResponse{
		RunID:    started.ID,
		Status:   started.Status,
		RunsUsed: started.RunsUsed,
		MaxRuns:  started.MaxRuns,
		LogPath:  runspec.LogPath(started.ID),
	})
}

// WithdrawRequest is POST /agent/run/withdraw: the reason lands on the run's card and audit trail.
type WithdrawRequest struct {
	RunID  int64  `json:"runId"`
	Reason string `json:"reason,omitempty"`
}

// HandleWithdraw implements POST /agent/run/withdraw: the proposing session retires its own run
// before it executes, so a corrected script can replace it instead of waiting for a rejection.
func (h *RunHandler) HandleWithdraw(w http.ResponseWriter, r *http.Request) {
	caller, ok := h.requireAgent(w, r, http.MethodPost)
	if !ok {
		return
	}
	var req WithdrawRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10)).Decode(&req); err != nil {
		http.Error(w, "invalid JSON body", http.StatusBadRequest)
		return
	}
	if req.RunID <= 0 {
		http.Error(w, "runId is required", http.StatusBadRequest)
		return
	}
	if _, ok := h.requireAgentRun(w, r, caller, req.RunID); !ok {
		return
	}
	withdrawn, derr := h.Decider.Withdraw(r.Context(), req.RunID, caller.Vessel, req.Reason)
	if derr != nil {
		writeRunError(w, derr)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"runId": withdrawn.ID, "status": withdrawn.Status})
}

// StatusResponse is GET /agent/run/status?runId=N.
type StatusResponse struct {
	RunID          int64    `json:"runId"`
	Status         string   `json:"status"`
	ExitCode       *int     `json:"exitCode,omitempty"`
	RunsUsed       int      `json:"runsUsed"`
	MaxRuns        int      `json:"maxRuns"`
	LogPath        string   `json:"logPath,omitempty"`
	Capabilities   []string `json:"capabilities,omitempty"`
	SHA256         string   `json:"sha256,omitempty"`
	ApproverEmail  string   `json:"approverEmail,omitempty"`
	RejectReason   string   `json:"rejectReason,omitempty"`
	GrantExpiresAt string   `json:"grantExpiresAt,omitempty"`
	// Output is the end of the run's recorded output, readable when the session-volume mirror is not.
	Output string `json:"output,omitempty"`
	// Runnable says whether a start would succeed right now, so the agent can
	// tell "approved and ready" from "approved but spent" without parsing dates.
	Runnable bool `json:"runnable"`
}

// statusOutputTail bounds the output GET /agent/run/status returns.
const statusOutputTail = 16 << 10

// HandleStatus implements GET /agent/run/status. With no runId it returns the caller's most
// recent run: what an agent resuming a turn wants to know.
func (h *RunHandler) HandleStatus(w http.ResponseWriter, r *http.Request) {
	caller, ok := h.requireAgent(w, r, http.MethodGet)
	if !ok {
		return
	}

	var run *runs.Run
	if raw := strings.TrimSpace(r.URL.Query().Get("runId")); raw != "" {
		id, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || id <= 0 {
			http.Error(w, "runId must be a positive integer", http.StatusBadRequest)
			return
		}
		run, ok = h.requireAgentRun(w, r, caller, id)
		if !ok {
			return
		}
	} else {
		list, err := h.Decider.Store().ListForVessel(r.Context(), caller.Vessel, 1)
		if err != nil {
			slog.WarnContext(r.Context(), "run status: list failed", "vessel", caller.Vessel, "err", err)
			http.Error(w, "failed to read runs", http.StatusInternalServerError)
			return
		}
		if len(list) == 0 {
			http.Error(w, "this session has proposed no runs", http.StatusNotFound)
			return
		}
		run = list[0]
	}

	resp := StatusResponse{
		RunID:         run.ID,
		Status:        run.Status,
		ExitCode:      run.ExitCode,
		RunsUsed:      run.RunsUsed,
		MaxRuns:       run.MaxRuns,
		LogPath:       runspec.LogPath(run.ID),
		Capabilities:  run.Capabilities,
		SHA256:        run.SHA256,
		ApproverEmail: run.ApproverEmail,
		RejectReason:  run.RejectReason,
		Runnable:      run.Runnable(time.Now()),
	}
	if run.GrantExpiresAt != nil {
		resp.GrantExpiresAt = run.GrantExpiresAt.UTC().Format(time.RFC3339)
	}
	text, err := h.Decider.Store().Log(r.Context(), run.ID, 0)
	if err != nil {
		slog.WarnContext(r.Context(), "run status: read output failed", "run", run.ID, "err", err)
	}
	resp.Output = runs.TailOutput(text, statusOutputTail)
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(resp)
}

// HandleCatalog implements GET /agent/run/capabilities: what this deployment can grant today, read before
// writing a script so the agent never proposes what is missing, and which secrets a run gets another value of.
func (h *RunHandler) HandleCatalog(w http.ResponseWriter, r *http.Request) {
	caller, ok := h.requireAgent(w, r, http.MethodGet)
	if !ok {
		return
	}
	var runSecrets []moduleapi.RunSecret
	if caller.SharedPolicy.Allowed(sharedpolicy.CapPersonalSecrets) {
		var err error
		runSecrets, err = h.Decider.Registry().RunSecrets(r.Context(), caller.VesselOwnerID)
		if err != nil {
			http.Error(w, "failed to read the owner's run secrets", http.StatusInternalServerError)
			return
		}
	}
	if runSecrets == nil {
		runSecrets = []moduleapi.RunSecret{}
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"capabilities": h.Decider.Registry().Catalog(),
		"runSecrets":   runSecrets,
		"limits": map[string]int{
			"maxScriptLines":  runspec.MaxScriptLines,
			"maxScriptBytes":  runspec.MaxScriptBytes,
			"maxCapabilities": runspec.MaxCapabilities,
			"maxTimeoutSecs":  runspec.MaxTimeoutSeconds,
			"maxRunSecs":      runspec.MaxRunSeconds,
			"defaultMaxRuns":  runs.DefaultMaxRuns,
			"maxRunsCeiling":  runs.MaxMaxRuns,
		},
	})
}

// writeRunError renders a decision HTTPError in the agent surface's JSON shape.
func writeRunError(w http.ResponseWriter, err *moduleapi.HTTPError) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(err.Status)
	_ = json.NewEncoder(w).Encode(map[string]string{"code": err.Code, "error": err.Message})
}

// writeAgentStoreError renders a store-level error.
func writeAgentStoreError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, runs.ErrNotFound):
		http.Error(w, "run not found", http.StatusNotFound)
	default:
		http.Error(w, "failed to read the run", http.StatusInternalServerError)
	}
}

// runNotes posts a run's decision and outcome into the chat that proposed it.
type runNotes struct{ chats moduleapi.ChatPoint }

func (n runNotes) RecordRunNote(ctx context.Context, run *runs.Run, text, kind string) {
	n.chats.Note(ctx, moduleapi.ChatRef{Vessel: run.VesselName, SessionKey: run.SessionKey}, text, moduleapi.ChatAction{
		Kind: kind, URL: fmt.Sprintf("/runs?run=%d", run.ID), Label: "Open run", Ref: strconv.FormatInt(run.ID, 10)})
}

// describeRunStart is /agent/run/start's chat note: the run it started and its status.
func describeRunStart(c moduleapi.AgentCall) (string, moduleapi.ChatAction, bool) {
	var resp StartResponse
	if json.Unmarshal(c.Resp, &resp) != nil || resp.RunID == 0 {
		return "", moduleapi.ChatAction{}, false
	}
	return fmt.Sprintf("Started approved run #%d (%s).", resp.RunID, resp.Status),
		moduleapi.ChatAction{Kind: runs.KindStart, URL: "/runs", Label: "Runs", Ref: fmt.Sprint(resp.RunID)}, true
}

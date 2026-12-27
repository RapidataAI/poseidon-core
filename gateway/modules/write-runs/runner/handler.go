// Package runner serves the write-run runner sidecar: claim an approved run (script and
// per-run credentials) and report its output back, behind core's runner token alone.
package runner

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/RapidataAI/poseidon-core/gateway/modules/write-runs/runs"
	"github.com/RapidataAI/poseidon-core/pkg/accessaudit"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
	"github.com/RapidataAI/poseidon-core/pkg/runspec"
)

// Handler serves /runner/claim and /runner/report.
type Handler struct {
	Decider *runs.Decider
	// Liveness keeps the vessel's pod up while a run heartbeats. Nil skips it.
	Liveness RunLiveness
	// PodsOnly refuses a vessel sidecar's claim: every execution then runs in a pod of its own. Its
	// reports still land, so a run it claimed before the switch finishes.
	PodsOnly bool
	// Vessels reads the run's vessel at claim time; moduleapi.Cluster is one.
	Vessels VesselReader
}

// VesselReader looks a vessel up by name.
type VesselReader interface {
	Vessel(ctx context.Context, name string) (moduleapi.VesselInfo, bool, error)
}

var errRunnerOutdated = errors.New("this run's runner is older than the gateway and may not receive credentials; " +
	"propose the run again: a run pod picks up the new runner once the deploy finishes, a session's runner " +
	"when the session sleeps and wakes on the current platform")

// outdatedRunner reports whether r comes from a runner older than the claim protocol credentials need.
func outdatedRunner(r *http.Request) bool {
	proto, err := strconv.Atoi(r.Header.Get(runspec.RunnerProtoHeader))
	return err != nil || proto < runspec.RunnerProto
}

var errOwnerChanged = errors.New("the session changed owner since the run was approved; propose it again")

// checkRunOwner refuses a run whose vessel no longer works for the run's author, or that neither the author
// nor an admin approved: the claim resolves the author's credentials, and a reassign keeps an approved grant.
func (h *Handler) checkRunOwner(ctx context.Context, run *runs.Run) error {
	if h.Vessels == nil {
		return errors.New("no vessel reader to confirm the session's owner")
	}
	v, ok, err := h.Vessels.Vessel(ctx, run.VesselName)
	if err != nil {
		return err
	}
	if !ok || v.OwnerID == "" || v.OwnerID != run.AuthorID {
		return errOwnerChanged
	}
	if herr := h.Decider.RequireApprovedByAuthorOrAdmin(ctx, run); herr != nil {
		return errors.New(herr.Message)
	}
	return nil
}

// RunLiveness stamps (or with nil clears) a vessel's run heartbeat; moduleapi.Runners is one.
type RunLiveness interface {
	Heartbeat(ctx context.Context, vessel string, at *time.Time) error
}

func (h *Handler) setRunHeartbeat(ctx context.Context, vessel string, at *time.Time) {
	if h.Liveness == nil {
		return
	}
	if err := h.Liveness.Heartbeat(ctx, vessel, at); err != nil {
		slog.WarnContext(ctx, "runner report: stamping the vessel's run heartbeat failed", "vessel", vessel, "err", err)
	}
}

// callerVessel is the vessel the runner token authenticated; "" off the sidecar surface.
func callerVessel(ctx context.Context) string {
	if v, ok := moduleapi.ViewerFromContext(ctx); ok && v.Surface == moduleapi.SurfaceSidecar {
		return v.Vessel
	}
	return ""
}

// callerRunPod is the run pod the runner token is bound to; "" off the sidecar surface or from a
// vessel's own sidecar.
func callerRunPod(ctx context.Context) string {
	if v, ok := moduleapi.ViewerFromContext(ctx); ok && v.Surface == moduleapi.SurfaceSidecar {
		return v.RunPod
	}
	return ""
}

// errNotThatRunsPod answers a run pod's token that is not the one the run recorded.
var errNotThatRunsPod = errors.New("token is not bound to that run's pod")

// podRun is the run a run pod's token may act on: the one that recorded that pod. wantID, when set,
// must name it.
func (h *Handler) podRun(ctx context.Context, pod string, wantID int64) (*runs.Run, error) {
	id, ok := runspec.RunOfPod(pod)
	if !ok || (wantID != 0 && wantID != id) {
		return nil, errNotThatRunsPod
	}
	run, err := h.Decider.Store().Get(ctx, id)
	if err != nil {
		return nil, err
	}
	if run.PodName == nil || *run.PodName != pod {
		return nil, errNotThatRunsPod
	}
	return run, nil
}

// HandleClaim implements POST /runner/claim: the runner token's own vessel collects one started
// run and the granted credentials, at most once (an empty runId takes the next; 204 when idle);
// a run pod's token collects only the run that recorded that pod.
func (h *Handler) HandleClaim(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	caller, pod := callerVessel(r.Context()), callerRunPod(r.Context())
	if pod == "" && (caller == "" || h.PodsOnly) {
		http.Error(w, "unauthenticated: runs here execute in pods of their own", http.StatusUnauthorized)
		return
	}
	if h.Decider == nil {
		http.Error(w, "the write-run loop is not available in this deployment", http.StatusServiceUnavailable)
		return
	}

	const maxClaimBodyBytes = 64 << 10
	r.Body = http.MaxBytesReader(w, r.Body, maxClaimBodyBytes)
	var req runspec.ClaimRequest
	// An empty body is a valid poll; reject only an oversized one.
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		if _, tooBig := errors.AsType[*http.MaxBytesError](err); tooBig {
			http.Error(w, "request body too large", http.StatusRequestEntityTooLarge)
			return
		}
	}

	store := h.Decider.Store()
	var run *runs.Run
	var err error
	var claimant *string
	switch {
	case pod != "":
		run, err = h.podRun(r.Context(), pod, req.RunID)
		if errors.Is(err, errNotThatRunsPod) || errors.Is(err, runs.ErrNotFound) {
			http.Error(w, errNotThatRunsPod.Error(), http.StatusUnauthorized)
			return
		}
		if err != nil {
			slog.WarnContext(r.Context(), "runner claim: read failed", "pod", pod, "err", err)
			http.Error(w, "failed to read the run", http.StatusInternalServerError)
			return
		}
		caller, req.RunID, claimant = run.VesselName, run.ID, &pod
	case req.RunID > 0:
		// The consuming UPDATE is the authority; this read only turns its ErrNotFound into the
		// precise refusal — a cross-vessel, an unapproved and an already-collected claim differ.
		run, err = store.Get(r.Context(), req.RunID)
	}
	if req.RunID > 0 {
		if err == nil {
			if !h.checkTargetedClaim(w, r, run, caller, pod) {
				return
			}
			run, err = store.Claim(r.Context(), req.RunID, caller, claimant)
		}
	} else {
		run, err = store.ClaimNext(r.Context(), caller)
	}
	if err != nil {
		if errors.Is(err, runs.ErrNotFound) {
			// Nothing (unclaimed) to do — for the boot-time catch-up claim the
			// common case. Cheap and quiet.
			w.WriteHeader(http.StatusNoContent)
			return
		}
		slog.WarnContext(r.Context(), "runner claim: read failed", "vessel", caller, "err", err)
		http.Error(w, "failed to read the run", http.StatusInternalServerError)
		return
	}

	// Resolve credentials LAST, and only for the granted capability set. Read
	// fresh from the mounted secrets on every claim: nothing is cached, so
	// rotating a secret takes effect on the next run rather than on a restart.
	var res runs.Resolved
	if run.AccessGrantsErr != nil {
		err = run.AccessGrantsErr
	} else if outdatedRunner(r) {
		err = errRunnerOutdated
	} else if err = h.checkRunOwner(r.Context(), run); err != nil {
		err = fmt.Errorf("refusing the author's credentials: %w", err)
	} else {
		var refs []runs.Ref
		refs, err = h.Decider.Registry().ParseCapabilities(run.Capabilities)
		if err == nil {
			author := moduleapi.Person{ID: run.AuthorID, Email: run.AuthorEmail}
			res, err = h.Decider.Registry().Resolve(r.Context(), author, refs, run.AccessGrants)
		}
	}
	if err != nil {
		slog.ErrorContext(r.Context(), "runner claim: credential resolution failed",
			"run", run.ID, "vessel", caller, "capabilities", run.Capabilities, "err", err)
		// Fail the run rather than leaving it 'running' with no runner able to
		// proceed — and say why in the audit log, since this is an ops problem
		// (a rotated or unmounted secret), not a script problem.
		_ = store.AppendLog(r.Context(), run.ID, "stderr",
			"gateway could not resolve the approved credentials: "+err.Error()+"\n")
		if finished, ferr := store.Finish(r.Context(), run.ID, 78); ferr == nil {
			h.Decider.NotifyFinished(r.Context(), finished, runs.EndedBeforeScript)
		}
		if errors.Is(err, errRunnerOutdated) {
			http.Error(w, err.Error(), http.StatusUpgradeRequired)
			return
		}
		http.Error(w, "credentials for the granted capabilities are unavailable", http.StatusServiceUnavailable)
		return
	}

	auditSecretsDelivered(r.Context(), run, res)
	slog.InfoContext(r.Context(), "runner claimed a run", "run", run.ID, "vessel", caller,
		"capabilities", run.Capabilities, "credentialKeys", len(res.Env), "sha256", run.SHA256)

	resp := runspec.ClaimResponse{
		RunID:           run.ID,
		Slug:            run.Slug,
		Script:          run.Script,
		Args:            run.Args,
		SHA256:          run.SHA256,
		Env:             res.Env,
		ConnectorKeys:   res.ConnectorKeys,
		Capabilities:    run.Capabilities,
		LogPath:         runspec.LogPath(run.ID),
		StallSeconds:    run.TimeoutSeconds,
		MaxSeconds:      runspec.MaxRunSeconds,
		DeadlineSeconds: run.TimeoutSeconds,
	}
	if len(run.AccessGrants) > 0 {
		stripped := make([]runspec.AccessGrant, len(run.AccessGrants))
		for i, g := range run.AccessGrants {
			stripped[i] = runspec.AccessGrant{Kind: g.Kind, Spec: g.Spec}
		}
		resp.AccessGrants = stripped
	}
	w.Header().Set("Content-Type", "application/json")
	_ = runspec.EncodeNoEscape(w, resp)
}

func auditSecretsDelivered(ctx context.Context, run *runs.Run, res runs.Resolved) {
	names := append(slices.Collect(maps.Keys(res.Env)), res.ConnectorKeys...)
	slices.Sort(names)
	accessaudit.Emit(ctx, "secrets delivered", accessaudit.EventSecretsDelivered,
		slog.String(accessaudit.KeyVessel, run.VesselName), slog.String(accessaudit.KeyOwner, run.AuthorID),
		slog.Int64(accessaudit.KeyRunID, run.ID), slog.String(accessaudit.KeySecretNames, strings.Join(names, ",")))
}

func (h *Handler) checkTargetedClaim(
	w http.ResponseWriter, r *http.Request, run *runs.Run, caller, pod string,
) bool {
	switch {
	case run.VesselName != caller:
		slog.WarnContext(r.Context(), "runner claim: cross-vessel claim refused",
			"run", run.ID, "runVessel", run.VesselName, "caller", caller)
		http.Error(w, "this run belongs to another session", http.StatusForbidden)
		return false
	case pod == "" && run.PodName != nil:
		http.Error(w, "this run executes in a pod of its own", http.StatusConflict)
		return false
	case run.Status != runspec.StatusRunning:
		// Not startable by claiming. A runner must never be able to promote a
		// proposed run into a running one — only a human approval plus an
		// explicit start does that.
		http.Error(w, "run "+run.Status+" is not claimable", http.StatusConflict)
		return false
	case run.ClaimedAt != nil:
		// Already collected once. At-most-once means this claim gets a
		// refusal, never a second copy of the script and credentials.
		http.Error(w, "run already claimed", http.StatusConflict)
		return false
	}
	return true
}

// HandleReport implements POST /runner/report: append a log chunk, stamp a heartbeat, or close the
// run with its exit code. These rows, not the pod's copy, are the audit record.
func (h *Handler) HandleReport(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	caller, pod := callerVessel(r.Context()), callerRunPod(r.Context())
	if caller == "" && pod == "" {
		http.Error(w, "unauthenticated", http.StatusUnauthorized)
		return
	}
	if h.Decider == nil {
		http.Error(w, "the write-run loop is not available in this deployment", http.StatusServiceUnavailable)
		return
	}

	const maxReportBodyBytes = 256 << 10
	r.Body = http.MaxBytesReader(w, r.Body, maxReportBodyBytes)
	var req runspec.ReportRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		if _, tooBig := errors.AsType[*http.MaxBytesError](err); tooBig {
			http.Error(w, "request body too large", http.StatusRequestEntityTooLarge)
			return
		}
		http.Error(w, "invalid JSON body", http.StatusBadRequest)
		return
	}
	if req.RunID <= 0 {
		http.Error(w, "runId is required", http.StatusBadRequest)
		return
	}

	store := h.Decider.Store()
	var run *runs.Run
	var err error
	if pod != "" {
		run, err = h.podRun(r.Context(), pod, req.RunID)
		if errors.Is(err, errNotThatRunsPod) || errors.Is(err, runs.ErrNotFound) {
			http.Error(w, errNotThatRunsPod.Error(), http.StatusUnauthorized)
			return
		}
	} else {
		run, err = store.Get(r.Context(), req.RunID)
	}
	if err != nil {
		if errors.Is(err, runs.ErrNotFound) {
			http.Error(w, "run not found", http.StatusNotFound)
			return
		}
		http.Error(w, "failed to read the run", http.StatusInternalServerError)
		return
	}
	switch {
	case pod != "":
		caller = run.VesselName
	case run.VesselName != caller:
		http.Error(w, "this run belongs to another session", http.StatusForbidden)
		return
	case run.PodName != nil:
		http.Error(w, "this run executes in a pod of its own", http.StatusForbidden)
		return
	}

	w.Header().Set("Content-Type", "application/json")

	if req.Heartbeat && !req.Done {
		if err := store.Heartbeat(r.Context(), req.RunID, run.PodName); err != nil {
			if errors.Is(err, runs.ErrNotFound) {
				_ = json.NewEncoder(w).Encode(runspec.ReportResponse{Accepted: false, Status: run.Status})
				return
			}
			slog.WarnContext(r.Context(), "runner report: heartbeat failed", "run", req.RunID, "err", err)
			http.Error(w, "failed to record the heartbeat", http.StatusInternalServerError)
			return
		}
		now := time.Now()
		h.setRunHeartbeat(r.Context(), caller, &now)
		_ = json.NewEncoder(w).Encode(runspec.ReportResponse{Accepted: true, Status: run.Status})
		return
	}

	if !req.Done {
		if req.Body == "" {
			_ = json.NewEncoder(w).Encode(runspec.ReportResponse{Accepted: true, Status: run.Status})
			return
		}
		if run.Status != runspec.StatusRunning {
			// The run already terminated (a sweeper timeout, most likely). Tell the
			// runner to stop streaming instead of letting it retry forever.
			_ = json.NewEncoder(w).Encode(runspec.ReportResponse{Accepted: false, Status: run.Status})
			return
		}
		body := truncateUTF8(req.Body, runspec.MaxLogChunkBytes)
		stream := req.Stream
		if stream != "stdout" && stream != "stderr" {
			stream = "stdout"
		}
		if err := store.AppendLog(r.Context(), req.RunID, stream, body); err != nil {
			slog.WarnContext(r.Context(), "runner report: append log failed", "run", req.RunID, "err", err)
			http.Error(w, "failed to record output", http.StatusInternalServerError)
			return
		}
		_ = json.NewEncoder(w).Encode(runspec.ReportResponse{Accepted: true, Status: run.Status})
		return
	}

	finished, err := store.FinishFrom(r.Context(), req.RunID, run.PodName, req.ExitCode)
	if err != nil {
		if errors.Is(err, runs.ErrNotFound) {
			// Already terminal — a duplicate report from a retrying runner. Idempotent
			// by design, so acknowledge rather than error.
			_ = json.NewEncoder(w).Encode(runspec.ReportResponse{Accepted: true, Status: run.Status})
			return
		}
		slog.WarnContext(r.Context(), "runner report: finish failed", "run", req.RunID, "err", err)
		http.Error(w, "failed to close the run", http.StatusInternalServerError)
		return
	}

	slog.InfoContext(r.Context(), "run finished", "run", finished.ID, "vessel", finished.VesselName,
		"status", finished.Status, "exit", req.ExitCode)
	h.setRunHeartbeat(r.Context(), caller, nil)
	// Wake the session with the result. For a short run the agent is usually
	// still on the turn and tailing the log; for a long one this is what brings
	// it back, exactly like the PR-CI watch.
	ending := runs.EndedScript
	if req.Setup {
		ending = runs.EndedBeforeScript
	}
	h.Decider.NotifyFinished(r.Context(), finished, ending)

	_ = json.NewEncoder(w).Encode(runspec.ReportResponse{Accepted: true, Status: finished.Status})
}

func truncateUTF8(s string, maxBytes int) string {
	if len(s) <= maxBytes {
		return s
	}
	n := maxBytes
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}

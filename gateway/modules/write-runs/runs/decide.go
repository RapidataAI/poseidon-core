package runs

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
	"github.com/RapidataAI/poseidon-core/pkg/runspec"
	"github.com/RapidataAI/poseidon-core/pkg/writerunsapi"
)

// Notifier delivers a turn into a node's own agent session, and a started
// execution into its runner. Implemented by *vessel.Router; an interface so
// this package doesn't import vessel, which would cycle through the gateway
// wiring.
//
// Both methods also WAKE a sleeping pod, which is load-bearing rather than
// incidental: a human may approve minutes after the session went to sleep, and
// the runner sidecar only exists while the pod does. The wake is what brings
// the runner back to be nudged.
type Notifier interface {
	EnqueuePrompt(ctx context.Context, name, sessionKey, prompt, source string) error
	// EnqueueRunDispatch queues a started run for the operator to dispatch to
	// the vessel's runner sidecar. The id is the whole payload — the runner
	// collects script and credentials itself over /runner/claim.
	EnqueueRunDispatch(ctx context.Context, name string, runID int64) error
}

// DecisionSource tags the acknowledgement in the operator's delivery logs and metrics,
// alongside "decomposition"/"report-up"/"review"; it is also the prompts' relay name.
const DecisionSource = "run-approval"

// Chat note kinds of a run's notes, under the "run" prefix the module claims. Persisted in
// chat history: never rename one.
const (
	KindStart     = "run.start"
	KindApproved  = "run.approved"
	KindRejected  = "run.rejected"
	KindExpired   = "run.expired"
	KindWithdrawn = "run.withdrawn"
	KindSucceeded = "run.succeeded"
	KindFailed    = "run.failed"
)

const codeInternal = "internal"

// Decider is the authority over a run's lifecycle transitions. Both human
// surfaces (the OIDC dashboard) and the agent surface (/agent/run/start) go
// through it, so an approval accepted in the browser behaves identically to a
// start triggered from the session — and neither can bypass a gate the other
// enforces.
//
// It mirrors decompose.Decider deliberately: this is the fourth instance of the
// same pattern (/agent/spawn, draft PRs, /agent/question, and now runs) where the
// agent proposes, the gateway holds authority, and a human commits.
type Decider struct {
	store    *Store
	registry *Registry
	notifier Notifier
	policy   moduleapi.Authz
	// Record, when set, posts each decision into the run's chat as an action note.
	Record NoteRecorder
	// Authors checks whether someone besides the owner can drive the run's vessel.
	Authors moduleapi.ChatAuthors
	// Pods, when set, starts each execution in a pod of its own instead of the vessel's runner sidecar.
	Pods RunPodLauncher
	// SidecarReady, when set and Pods is not, refuses a start the vessel's live pod has no runner for.
	SidecarReady func(ctx context.Context, vessel string) error

	hooks hooks
}

// RunPodLauncher places a vessel's next run pod before a start spends a unit; an error refuses the start.
// The RunPodLaunch it returns creates that pod, named by the started run's PodName.
type RunPodLauncher interface {
	Prepare(ctx context.Context, vessel string) (RunPodLaunch, error)
}

// RunPodLaunch creates one started execution's pod where Prepare placed it.
type RunPodLaunch func(ctx context.Context, run Run) error

// errRunPodUnavailable is the code of a start whose pod could not be placed or created, nothing having run;
// errRunOutcomeUnknown of one whose pod may have run anyway.
const (
	errRunPodUnavailable = "run_pod_unavailable"
	errRunOutcomeUnknown = "run_outcome_unknown"
)

// refundTimeout bounds giving back a run whose pod create failed, whatever its request's context.
const refundTimeout = 10 * time.Second

// launchFailedExit closes an execution that never got, or lost, its pod: EX_TEMPFAIL.
const launchFailedExit = 75

// NoteRecorder posts a short note about a run into the chat that proposed it.
type NoteRecorder interface {
	RecordRunNote(ctx context.Context, run *Run, text, kind string)
}

var promptOpening = regexp.MustCompile(`^Run #\d+ \(`)

// IsWakePrompt reports whether a user turn is the echo of a prompt this package sent.
func IsWakePrompt(text string) bool { return promptOpening.MatchString(strings.TrimSpace(text)) }

func (d *Decider) note(ctx context.Context, run *Run, text, kind string) {
	if d.Record != nil {
		d.Record.RecordRunNote(ctx, run, text, kind)
	}
}

// NewDecider wires a Decider. notifier may be nil (the session then isn't told about the
// decision); a nil policy allows every approver.
func NewDecider(store *Store, registry *Registry, notifier Notifier, policy moduleapi.Authz) *Decider {
	return &Decider{store: store, registry: registry, notifier: notifier, policy: policy}
}

// Store exposes the underlying store to handlers that only need to read.
func (d *Decider) Store() *Store { return d.store }

// Registry exposes the capability registry (the catalog endpoint reads it).
func (d *Decider) Registry() *Registry { return d.registry }

// Propose registers an agent's proposal; it confers nothing until a person approves it.
func (d *Decider) Propose(ctx context.Context, p Proposal) (*Run, error) {
	run, err := d.store.Propose(ctx, p)
	if err == nil {
		d.transitioned(ctx, run, p.VesselName)
	}
	return run, err
}

// ApproveRequest is a human's approval, as the dashboard sends it.
type ApproveRequest struct {
	Approver moduleapi.Person
	// TTLMinutes / MaxRuns widen the default grant (1 run / 30 min) up to the
	// ceiling (5 runs / 8h). Zero means "use the default".
	TTLMinutes int
	MaxRuns    int
	// Capabilities, when non-empty, NARROWS the granted set. Widening is refused:
	// the human reviewed these bytes under the proposed ask, and a capability
	// they add is one nobody reviewed the script against.
	Capabilities []string
	// StartNow is "Approve & run" — create the grant and spend the first unit
	// immediately, so the common case is one click.
	StartNow bool
	// SHA256, when set, must match the run's hash; required for runs with v2 accessGrants so
	// stale browser tabs cannot blind-approve grants they could not render.
	SHA256 string
}

// Approve creates the grant for a proposed run, and optionally starts it.
func (d *Decider) Approve(ctx context.Context, id int64, req ApproveRequest) (*Run, *moduleapi.HTTPError) {
	run, err := d.store.Get(ctx, id)
	if err != nil {
		return nil, notFoundOr(err, "failed to read the run")
	}
	if run.Status != runspec.StatusProposed {
		return nil, &moduleapi.HTTPError{Status: http.StatusConflict, Code: "not_proposed",
			Message: fmt.Sprintf("run %d is %s, not awaiting approval", id, run.Status)}
	}
	if !d.canApprove(ctx, req.Approver.ID) {
		return nil, &moduleapi.HTTPError{
			Status: http.StatusForbidden, Code: "forbidden", Message: "your account is not permitted to approve a run",
		}
	}
	if herr := d.CanApproveOrStart(ctx, run, req.Approver.ID); herr != nil {
		return nil, herr
	}
	if herr := d.RefuseUngranted(ctx, run.AuthorID, run.Capabilities); herr != nil {
		return nil, herr
	}
	if run.AccessGrantsErr != nil {
		return nil, &moduleapi.HTTPError{Status: http.StatusUnprocessableEntity, Code: "access_grants",
			Message: "this run's stored access grants are unreadable; propose the run again"}
	}
	if req.SHA256 != "" && req.SHA256 != run.SHA256 {
		return nil, &moduleapi.HTTPError{Status: http.StatusConflict, Code: "sha256_mismatch",
			Message: "the reviewed hash does not match this run; refresh and review again"}
	}
	if len(run.AccessGrants) > 0 && req.SHA256 == "" {
		return nil, &moduleapi.HTTPError{Status: http.StatusConflict, Code: "stale_client",
			Message: "refresh the page to review this run's declared access grants before approving"}
	}

	// Re-validate the capability set at approval time, not just at propose time.
	// A capability can become unavailable between the two (a secret rotated out,
	// an allowlist tightened), and approving a grant the gateway cannot fulfil
	// would produce a confusing claim-time failure after the human already
	// committed.
	proposed, perr := d.registry.ParseCapabilities(run.Capabilities)
	if perr != nil {
		return nil, &moduleapi.HTTPError{
			Status: http.StatusUnprocessableEntity, Code: "bad_capabilities", Message: perr.Error(),
		}
	}
	granted := proposed
	if len(req.Capabilities) > 0 {
		narrowed, nerr := d.registry.ParseCapabilities(req.Capabilities)
		if nerr != nil {
			return nil, &moduleapi.HTTPError{Status: http.StatusBadRequest, Code: "bad_capabilities", Message: nerr.Error()}
		}
		if !IsSubset(narrowed, proposed) {
			return nil, &moduleapi.HTTPError{Status: http.StatusBadRequest, Code: "capabilities_widened",
				Message: "an approval may only narrow the proposed capability set, never add to it — " +
					"the script was reviewed against what it asked for"}
		}
		if len(narrowed) == 0 {
			return nil, &moduleapi.HTTPError{Status: http.StatusBadRequest, Code: "empty_capabilities",
				Message: "the approved capability set is empty; reject instead"}
		}
		granted = narrowed
	}
	author := moduleapi.Person{ID: run.AuthorID, Email: run.AuthorEmail}
	if verr := d.registry.ValidateFor(ctx, author, granted); verr != nil {
		return nil, &moduleapi.HTTPError{
			Status: http.StatusUnprocessableEntity, Code: "capability_unavailable", Message: verr.Error(),
		}
	}
	// Re-validate declared grants against the granted capability set and confirm they still match what was hashed.
	validated, verr := d.registry.ValidateAccess(ctx, author, granted, run.AccessGrants)
	if verr != nil {
		return nil, &moduleapi.HTTPError{Status: http.StatusUnprocessableEntity, Code: "access_grants", Message: verr.Error()}
	}
	gotHash, herr := runspec.ApprovalHash(run.Script, run.Args, validated)
	if herr != nil || gotHash != run.SHA256 {
		return nil, &moduleapi.HTTPError{Status: http.StatusUnprocessableEntity, Code: "access_grants",
			Message: "declared access grants no longer match what the granted capabilities accept; propose the run again"}
	}

	view := run.View(true)
	view.Capabilities = Strings(granted)
	if herr := d.consultGates(ctx, view, req.Approver, writerunsapi.GateApprove); herr != nil {
		return nil, herr
	}
	approved, err := d.store.Approve(ctx, id, ApprovalTerms{
		ApproverID:    req.Approver.ID,
		ApproverEmail: req.Approver.Email,
		TTL:           time.Duration(req.TTLMinutes) * time.Minute,
		MaxRuns:       req.MaxRuns,
		Capabilities:  granted,
	})
	if err != nil {
		// ErrNotFound here is the concurrent-decision race: the guarded UPDATE
		// matched nothing because someone else decided it first.
		if errors.Is(err, ErrNotFound) {
			return nil, &moduleapi.HTTPError{
				Status: http.StatusConflict, Code: "already_decided",
				Message: "this run was just decided by someone else",
			}
		}
		return nil, &moduleapi.HTTPError{
			Status: http.StatusInternalServerError, Code: codeInternal, Message: "failed to record the approval",
		}
	}
	d.transitioned(ctx, approved, req.Approver.Email)
	slog.InfoContext(ctx, "run approved", "run", id, "vessel", approved.VesselName,
		"approver", req.Approver.ID, "capabilities", strings.Join(approved.Capabilities, ","),
		"maxRuns", approved.MaxRuns, "startNow", req.StartNow)

	if req.StartNow {
		started, serr := d.Start(ctx, id, req.Approver, req.Approver.Email)
		if serr != nil {
			// The grant stands even if the immediate start failed — the human's
			// decision is recorded, and the session can trigger it with "run it".
			d.notifyApproved(ctx, approved, false, serr.Code == errRunOutcomeUnknown)
			return approved, serr
		}
		d.notifyApproved(ctx, started, true, false)
		return started, nil
	}
	d.notifyApproved(ctx, approved, false, false)
	return approved, nil
}

// Reject declines a proposal for its author or an admin; unlike approval it needs no approve capability,
// since declining grants nothing.
func (d *Decider) Reject(ctx context.Context, id int64, approver moduleapi.Person,
	reason string) (*Run, *moduleapi.HTTPError) {
	run, err := d.store.Get(ctx, id)
	if err != nil {
		return nil, notFoundOr(err, "failed to read the run")
	}
	if !d.AuthorOrAdmin(ctx, run, approver.ID) {
		return nil, &moduleapi.HTTPError{Status: http.StatusForbidden, Code: "not_author",
			Message: "only the session's owner or an admin can reject this run"}
	}
	run, err = d.store.Reject(ctx, id, approver, strings.TrimSpace(reason))
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			return nil, &moduleapi.HTTPError{
				Status: http.StatusConflict, Code: "not_proposed", Message: "this run is not awaiting approval",
			}
		}
		return nil, &moduleapi.HTTPError{
			Status: http.StatusInternalServerError, Code: codeInternal, Message: "failed to record the rejection",
		}
	}
	d.transitioned(ctx, run, approver.Email)
	slog.InfoContext(ctx, "run rejected", "run", id, "vessel", run.VesselName, "approver", approver.ID)
	d.notifyRejected(ctx, run)
	return run, nil
}

// Withdraw retires a run at the request of the session that proposed it. The chat gets a note, not a
// wake: the agent asked for this itself.
func (d *Decider) Withdraw(ctx context.Context, id int64, vessel, reason string) (*Run, *moduleapi.HTTPError) {
	run, err := d.store.Withdraw(ctx, id, vessel, strings.TrimSpace(reason))
	if errors.Is(err, ErrNotFound) {
		return nil, &moduleapi.HTTPError{Status: http.StatusConflict, Code: "not_withdrawable",
			Message: "only a proposed or approved run that is not executing can be withdrawn"}
	}
	if err != nil {
		return nil, &moduleapi.HTTPError{
			Status: http.StatusInternalServerError, Code: codeInternal, Message: "failed to record the withdrawal",
		}
	}
	d.transitioned(ctx, run, vessel)
	slog.InfoContext(ctx, "run withdrawn", "run", id, "vessel", vessel)
	text := fmt.Sprintf("Run **#%d** (%s) withdrawn by the session. Nothing ran.", run.ID, describe(run))
	if r := strings.Join(strings.Fields(run.RejectReason), " "); r != "" {
		text += "\n\n> " + r
	}
	d.note(ctx, run, text, KindWithdrawn)
	return run, nil
}

// Start spends one unit of an approved grant. Both "run it" from the session and
// "Approve & run" from the dashboard land here, so there is exactly one place
// where a grant is consumed.
//
// The phrase "run it" carries no authority of its own — it is a trigger, not a
// permission. Everything that decides whether the trigger does anything (the
// hash the grant is bound to, the capability set, the TTL, the remaining budget)
// was fixed at approval time and is re-checked inside one atomic UPDATE here.
// actor is the person a gate is asked about; recordAs names them, or the vessel, in the run's trail.
func (d *Decider) Start(
	ctx context.Context, id int64, actor moduleapi.Person, recordAs string,
) (*Run, *moduleapi.HTTPError) {
	run, err := d.store.Get(ctx, id)
	if err != nil {
		return nil, notFoundOr(err, "failed to read the run")
	}
	if herr := d.CanApproveOrStart(ctx, run, actor.ID); herr != nil {
		return nil, herr
	}

	if !run.Runnable(time.Now()) {
		return nil, d.explainUnstartable(ctx, id, run)
	}
	if herr := d.RequireApprovedByAuthorOrAdmin(ctx, run); herr != nil {
		return nil, herr
	}
	if herr := d.RefuseUngranted(ctx, run.AuthorID, run.Capabilities); herr != nil {
		return nil, herr
	}
	if herr := d.consultGates(ctx, run.View(true), actor, writerunsapi.GateStart); herr != nil {
		return nil, herr
	}
	if d.Pods == nil && d.SidecarReady != nil {
		if err := d.SidecarReady(ctx, run.VesselName); err != nil {
			return nil, &moduleapi.HTTPError{Status: http.StatusServiceUnavailable, Code: errRunPodUnavailable,
				Message: "nothing was started and the grant is unspent: " + err.Error()}
		}
	}
	var launch RunPodLaunch
	if d.Pods != nil {
		if launch, err = d.Pods.Prepare(ctx, run.VesselName); err != nil {
			return nil, &moduleapi.HTTPError{Status: http.StatusServiceUnavailable, Code: errRunPodUnavailable,
				Message: "this run cannot get a pod yet, so nothing was started and the grant is unspent: " + err.Error()}
		}
	}
	// One execution per vessel at a time: the unique index refuses a second on one disk.
	started, err := d.store.Start(ctx, id, recordAs, d.Pods != nil)
	if errors.Is(err, ErrAlreadyRunning) {
		return nil, &moduleapi.HTTPError{Status: http.StatusConflict, Code: "already_running",
			Message: "another approved run is already executing in this session; wait for it to finish"}
	}
	if err == nil {
		d.transitioned(ctx, started, recordAs)
		slog.InfoContext(ctx, "run started", "run", id, "vessel", started.VesselName,
			"actor", recordAs, "attempt", started.RunsUsed, "maxRuns", started.MaxRuns)
		if launch != nil {
			return d.launch(ctx, started, launch)
		}
		d.dispatch(ctx, started)
		return started, nil
	}
	if !errors.Is(err, ErrNotFound) {
		return nil, &moduleapi.HTTPError{
			Status: http.StatusInternalServerError, Code: codeInternal, Message: "failed to start the run",
		}
	}

	// The atomic start matched no row. Re-read to say precisely why, because
	// "409" alone leaves the agent guessing whether to wait, re-propose, or ask.
	return nil, d.explainUnstartable(ctx, id, run)
}

// explainUnstartable turns a failed start into the specific reason, and expires
// a grant whose window has closed so the card stops offering a button that
// cannot work.
func (d *Decider) explainUnstartable(ctx context.Context, id int64, prior *Run) *moduleapi.HTTPError {
	run, err := d.store.Get(ctx, id)
	if err != nil {
		run = prior
	}
	switch {
	case run.Status == runspec.StatusProposed:
		return &moduleapi.HTTPError{Status: http.StatusConflict, Code: "not_approved",
			Message: "this run has not been approved yet — a human has to approve the script first"}
	case run.Status == runspec.StatusRejected:
		return &moduleapi.HTTPError{Status: http.StatusConflict, Code: "rejected",
			Message: "this run was rejected: " + run.RejectReason}
	case run.Status == runspec.StatusRunning:
		return &moduleapi.HTTPError{
			Status: http.StatusConflict, Code: "already_running", Message: "this run is already executing",
		}
	case run.Status == runspec.StatusExpired:
		return &moduleapi.HTTPError{Status: http.StatusConflict, Code: "expired",
			Message: "this grant has expired — propose the script again to get a fresh approval"}
	case run.RunsUsed >= run.MaxRuns:
		d.expire(ctx, id, "budget spent")
		return &moduleapi.HTTPError{
			Status: http.StatusConflict, Code: "budget_spent",
			Message: fmt.Sprintf("this grant allowed %d run(s) and all have been used — propose again for a fresh approval",
				run.MaxRuns),
		}
	case run.GrantExpiresAt == nil || !run.GrantExpiresAt.After(time.Now()):
		d.expire(ctx, id, "TTL")
		return &moduleapi.HTTPError{Status: http.StatusConflict, Code: "expired",
			Message: "this grant's time window has closed — propose the script again to get a fresh approval"}
	default:
		return &moduleapi.HTTPError{Status: http.StatusConflict, Code: "not_runnable",
			Message: fmt.Sprintf("run %d is %s and cannot be started", id, run.Status)}
	}
}

// expire retires a grant whose window closed, so the card stops offering a start.
func (d *Decider) expire(ctx context.Context, id int64, why string) {
	run, err := d.store.Expire(ctx, id)
	if err == nil {
		d.transitioned(ctx, run, "gateway")
	} else if !errors.Is(err, ErrNotFound) {
		slog.WarnContext(ctx, "run: expire failed", "run", id, "after", why, "err", err)
	}
}

// The write-runs permissions: PermUse is a person's use of one capability, checked on its name for the run's
// author; PermDecideAny lets a person read, reject, approve and start anyone's runs, as the author would.
const (
	PermUse       moduleapi.Permission = "write-runs.use"
	PermDecideAny moduleapi.Permission = "write-runs.decide-any"
)

// RefuseUngranted refuses a run whose author may not use one of caps, whatever credential backs it.
func (d *Decider) RefuseUngranted(ctx context.Context, authorID string, caps []string) *moduleapi.HTTPError {
	if d.policy == nil {
		return nil
	}
	for _, c := range caps {
		name, _, _ := strings.Cut(c, "->")
		if !d.policy.CanOn(ctx, authorID, PermUse, name) {
			return &moduleapi.HTTPError{Status: http.StatusForbidden, Code: "capability_not_granted",
				Message: "the session's owner may not use the " + name + " capability: no role of theirs grants " +
					string(PermUse) + " on it"}
		}
	}
	return nil
}

// canApprove is core's policy (it fails closed); Approve also requires the run's author or an admin.
func (d *Decider) canApprove(ctx context.Context, userID string) bool {
	return d.policy == nil || d.policy.Can(ctx, userID, moduleapi.CapApproveRun)
}

var errNotAuthor = &moduleapi.HTTPError{Status: http.StatusForbidden, Code: "not_author",
	Message: "only the session's owner or an admin can approve or start this run: it runs with the owner's credentials"}

// RequireApprovedByAuthorOrAdmin refuses a grant whose approver no longer qualifies to approve it:
// a demoted admin's grant lapses, and a non-owner admin's grant lapses if the vessel is shared.
func (d *Decider) RequireApprovedByAuthorOrAdmin(ctx context.Context, run *Run) *moduleapi.HTTPError {
	herr := d.CanApproveOrStart(ctx, run, run.ApproverID)
	if herr == nil && !d.canApprove(ctx, run.ApproverID) {
		herr = &moduleapi.HTTPError{Status: http.StatusForbidden}
	}
	if herr == nil {
		return nil
	}
	if herr.Status != http.StatusForbidden {
		return herr
	}
	return &moduleapi.HTTPError{Status: http.StatusForbidden, Code: "not_author_approved",
		Message: "this run was approved by " + run.ApproverEmail + ", who may not approve runs for this session, " +
			"and runs with the owner's credentials; propose it again for the owner to approve"}
}

// CanApproveOrStart reports whether userID may approve or start run: the owner always qualifies,
// while a non-owner admin qualifies only when the vessel is not shared.
func (d *Decider) CanApproveOrStart(ctx context.Context, run *Run, userID string) *moduleapi.HTTPError {
	if userID != "" && userID == run.AuthorID {
		return nil
	}
	if !d.AuthorOrAdmin(ctx, run, userID) {
		return errNotAuthor
	}
	if d.Authors == nil {
		return &moduleapi.HTTPError{Status: http.StatusServiceUnavailable, Code: "share_check_unavailable",
			Message: "cannot resolve who shares this vessel; retry shortly"}
	}
	shared, err := d.Authors.SharedBeyondOwner(ctx, run.VesselName, run.AuthorID)
	if err != nil {
		slog.WarnContext(ctx, "write-runs: reading who shares vessel failed", "vessel", run.VesselName, "err", err)
		return &moduleapi.HTTPError{Status: http.StatusServiceUnavailable, Code: "share_check_unavailable",
			Message: "could not resolve who shares this vessel; retry shortly"}
	}
	if shared {
		return &moduleapi.HTTPError{
			Status: http.StatusForbidden, Code: "not_author",
			Message: "this vessel is shared with another person, so only the session's owner can approve " +
				"or start its write-runs",
		}
	}
	return nil
}

// AuthorOrAdmin lets the run's author and admins reject and read a run (and approve/start on
// private vessels via CanApproveOrStart). Admins act for the author: runs execute with the author's credentials.
func (d *Decider) AuthorOrAdmin(ctx context.Context, run *Run, userID string) bool {
	if userID == "" {
		return false
	}
	if userID == run.AuthorID {
		return true
	}
	if d.policy == nil {
		return false
	}
	return d.policy.Can(ctx, userID, PermDecideAny)
}

// dispatch queues a just-started run onto its vessel's CR for the operator to
// hand to the runner sidecar. The grant unit is already spent, so a failed
// enqueue is logged loudly rather than returned: the run stands, no runner will
// be nudged for it, and the sweeper fails it when its wall clock lapses — the
// at-most-once trade, a lost execution over a possible double one. The runner's
// own boot-time catch-up claim covers the common recovery (a pod or sidecar
// restart) before the sweeper ever has to.
func (d *Decider) dispatch(ctx context.Context, run *Run) {
	if d.notifier == nil {
		return
	}
	if err := d.notifier.EnqueueRunDispatch(ctx, run.VesselName, run.ID); err != nil {
		slog.ErrorContext(ctx,
			"run: dispatch enqueue failed; the sweeper will fail this run unless a runner restart claims it",
			"run", run.ID, "vessel", run.VesselName, "err", err)
	}
}

// launch creates the pod Start recorded. A pod that cannot be created fails the run and gives its unit
// back, unless its runner claimed it after all: then it is started.
func (d *Decider) launch(ctx context.Context, run *Run, launch RunPodLaunch) (*Run, *moduleapi.HTTPError) {
	err := launch(ctx, *run)
	if err == nil {
		return run, nil
	}
	slog.ErrorContext(ctx, "run: creating its pod failed; failing the run", "run", run.ID, "pod", run.PodName, "err", err)
	cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), refundTimeout)
	defer cancel()
	why := "the gateway could not create the run's pod: " + err.Error()
	refunded, rerr := d.Refund(cleanup, run.ID, run.PodName, why, false)
	if refunded {
		return nil, &moduleapi.HTTPError{Status: http.StatusServiceUnavailable, Code: errRunPodUnavailable,
			Message: "the run's pod could not be created, so nothing ran and the grant is unspent"}
	}
	// The refund matched nothing or failed: the pod may have claimed the run, or the worker settled it.
	cur, gerr := d.store.Get(cleanup, run.ID)
	if gerr == nil && cur.ClaimedAt != nil && samePod(cur.PodName, run.PodName) {
		slog.WarnContext(ctx, "run: its pod claimed it although its create failed", "run", run.ID)
		return cur, nil
	}
	slog.ErrorContext(ctx, "run: its pod's create failed and the run could not be given back", "run", run.ID,
		"refundErr", rerr, "readErr", gerr)
	return nil, &moduleapi.HTTPError{Status: http.StatusServiceUnavailable, Code: errRunOutcomeUnknown,
		Message: "the run's pod could not be created and its outcome is unknown; read the run's status"}
}

func samePod(a, b *string) bool { return a != nil && b != nil && *a == *b }

// Fail closes a running execution still recorded in pod as EX_TEMPFAIL with why in its log, and tells
// the session.
func (d *Decider) Fail(ctx context.Context, id int64, pod *string, why string) {
	if finished, err := d.store.FinishFrom(ctx, id, pod, launchFailedExit); err == nil {
		_ = d.store.AppendLog(ctx, id, "stderr", why+"\n")
		d.NotifyFinished(ctx, finished, EndedBeforeScript)
	}
}

// Refund fails an execution no runner claimed, still recorded in pod, and gives its unit back, with why
// in its log and a chat note; prompt also tells the session it may start the run again. False when no
// such execution was left; an error when the refund could not be tried.
func (d *Decider) Refund(ctx context.Context, id int64, pod *string, why string, prompt bool) (bool, error) {
	run, err := d.store.Refund(ctx, id, pod, launchFailedExit)
	if errors.Is(err, ErrNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	d.refunded(ctx, run, why, prompt)
	return true, nil
}

// RefundAttempt is Refund guarded additionally on pod_attempt to close sidecar restart races.
func (d *Decider) RefundAttempt(
	ctx context.Context, id int64, pod *string, attempt int, why string, prompt bool,
) (bool, error) {
	run, err := d.store.RefundAttempt(ctx, id, pod, attempt, launchFailedExit)
	if errors.Is(err, ErrNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	d.refunded(ctx, run, why, prompt)
	return true, nil
}

func (d *Decider) refunded(ctx context.Context, run *Run, why string, prompt bool) {
	d.transitioned(ctx, run, "gateway")
	_ = d.store.AppendLog(ctx, run.ID, "stderr", "nothing ran: "+why+"\n")
	d.note(ctx, run, fmt.Sprintf("Run **#%d** (%s) did not start: %s. Its run is given back.", run.ID, describe(run), why),
		KindFailed)
	if !prompt || d.notifier == nil {
		return
	}
	text := fmt.Sprintf("Run #%d (%s) did not start: %s.\n\nNothing ran and the grant's run is given back; "+
		"start it again once the cause is gone (POST /agent/run/start).\n", run.ID, describe(run), why)
	if err := d.notifier.EnqueuePrompt(ctx, run.VesselName, run.SessionKey, text, DecisionSource); err != nil {
		slog.WarnContext(ctx, "run: telling the session its run did not start failed", "run", run.ID, "err", err)
	}
}

// --- session acknowledgements ---

// notifyApproved tells the session its script was approved, and whether it is
// already running. Without this the agent learns nothing after it ends its turn
// on the proposal — it could not tell an approval from a still-pending one.
// uncertain is a start whose pod may have run although the start failed.
func (d *Decider) notifyApproved(ctx context.Context, run *Run, started, uncertain bool) {
	text := fmt.Sprintf("Run **#%d** (%s) approved by %s", run.ID, describe(run), run.ApproverEmail)
	if started {
		text += " and started"
	}
	d.note(ctx, run, text+".", KindApproved)
	if d.notifier == nil {
		return
	}
	prompt := buildApprovalPrompt(run, started, uncertain)
	if err := d.notifier.EnqueuePrompt(ctx, run.VesselName, run.SessionKey, prompt, DecisionSource); err != nil {
		slog.WarnContext(ctx, "run: acknowledge approval to session failed",
			"run", run.ID, "vessel", run.VesselName, "err", err)
	}
}

// notifyRejected tells the session its script was declined and why, so it fixes
// the script or asks — rather than waiting for a run that will never happen.
func (d *Decider) notifyRejected(ctx context.Context, run *Run) {
	text := fmt.Sprintf("Run **#%d** (%s) rejected by %s. Nothing ran.", run.ID, describe(run), run.ApproverEmail)
	if r := strings.Join(strings.Fields(run.RejectReason), " "); r != "" {
		text += "\n\n> " + r
	}
	d.note(ctx, run, text, KindRejected)
	if d.notifier == nil {
		return
	}
	prompt := buildRejectionPrompt(run)
	if err := d.notifier.EnqueuePrompt(ctx, run.VesselName, run.SessionKey, prompt, DecisionSource); err != nil {
		slog.WarnContext(ctx, "run: acknowledge rejection to session failed",
			"run", run.ID, "vessel", run.VesselName, "err", err)
	}
}

// NotifyExpired tells a session and the run's subscribers a grant it was holding has lapsed.
// Called by the sweeper.
func (d *Decider) NotifyExpired(ctx context.Context, run *Run) {
	d.transitioned(ctx, run, "gateway")
	d.note(ctx, run, fmt.Sprintf("Run **#%d** (%s) expired before it was run.", run.ID, describe(run)), KindExpired)
	if d.notifier == nil {
		return
	}
	prompt := fmt.Sprintf("Run #%d (%s) expired before it was run — its approval window closed.\n\n"+
		"Nothing was executed. If the repair still needs doing, propose it again (POST /agent/run/propose) "+
		"so a human can review the current script; do not assume the old approval still stands.\n",
		run.ID, describe(run))
	if err := d.notifier.EnqueuePrompt(ctx, run.VesselName, run.SessionKey, prompt, DecisionSource); err != nil {
		slog.WarnContext(ctx, "run: acknowledge expiry to session failed",
			"run", run.ID, "vessel", run.VesselName, "err", err)
	}
}

// Ending is how far a finished run got, which decides what its completion turn may claim.
type Ending int

const (
	// EndedScript: the script ran, and the runner mirrored its output to the session volume.
	EndedScript Ending = iota
	// EndedBeforeScript: Poseidon's setup failed (credentials, the run's pod, a connector); nothing ran.
	EndedBeforeScript
	// EndedUnreported: the runner stopped reporting, so how far the script got is unknown.
	EndedUnreported
)

// failedOutputTail bounds the output a failed run's completion turn quotes.
const failedOutputTail = 3000

// NotifyFinished tells a session and the run's subscribers its run is done. Short runs are usually read by
// the agent tailing the log file itself; this is what makes a LONG run work —
// the agent ends its turn and is woken on completion, exactly like the PR-CI
// watch.
func (d *Decider) NotifyFinished(ctx context.Context, run *Run, ending Ending) {
	d.transitioned(ctx, run, "")
	exit := -1
	if run.ExitCode != nil {
		exit = *run.ExitCode
	}
	succeeded := run.Status == runspec.StatusSucceeded
	switch {
	case succeeded:
		d.note(ctx, run, fmt.Sprintf("Run **#%d** (%s) finished, exit 0.", run.ID, describe(run)), KindSucceeded)
	case ending == EndedBeforeScript:
		d.note(ctx, run, fmt.Sprintf("Run **#%d** (%s) failed before its script started, exit %d.",
			run.ID, describe(run), exit), KindFailed)
	default:
		d.note(ctx, run, fmt.Sprintf("Run **#%d** (%s) failed, exit %d.", run.ID, describe(run), exit), KindFailed)
	}
	if d.notifier == nil {
		return
	}
	var b strings.Builder
	switch {
	case succeeded:
		fmt.Fprintf(&b, "Run #%d (%s) finished — exit 0.\n\n", run.ID, describe(run))
	case ending == EndedBeforeScript:
		fmt.Fprintf(&b, "Run #%d (%s) FAILED before its script started — exit %d. Poseidon's own setup failed "+
			"(credentials, the run's pod or a connector), so nothing ran and your script is not the cause.\n\n",
			run.ID, describe(run), exit)
	case ending == EndedUnreported:
		fmt.Fprintf(&b, "Run #%d (%s) FAILED — exit %d. The runner stopped reporting, so how far the script got "+
			"is unknown: check the target's state before anything else.\n\n", run.ID, describe(run), exit)
	default:
		fmt.Fprintf(&b, "Run #%d (%s) FAILED — exit %d.\n\n", run.ID, describe(run), exit)
	}
	if ending == EndedScript {
		fmt.Fprintf(&b, "Full output: %s\n", runspec.LogPath(run.ID))
	}
	fmt.Fprintf(&b, "Audit entry: run %d (capabilities %s); GET /agent/run/status?runId=%d returns its output.\n\n",
		run.ID, strings.Join(run.Capabilities, ", "), run.ID)
	if !succeeded {
		if tail := d.outputTail(ctx, run.ID, failedOutputTail); tail != "" {
			fmt.Fprintf(&b, "Its last output:\n\n```\n%s\n```\n\n", strings.TrimRight(tail, "\n"))
		}
	}
	switch {
	case succeeded:
		b.WriteString("Read the log, report what actually changed to the human in concrete numbers, and then ask " +
			"the question this loop exists to ask: does the durable fix belong in a PR? The one-shot repair is done; " +
			"the code change that prevents a repeat is not.\n")
	case ending == EndedBeforeScript:
		b.WriteString("Do not change the script for this. Tell the human the setup error above; once it is fixed, " +
			"start the run again if GET /agent/run/status says runnable, else propose the same bytes again.\n")
	default:
		b.WriteString("Read the output to find out why before doing anything else. Do NOT re-trigger the same script " +
			"hoping for a different result — if the script needs a change, that is a new proposal with a new hash, " +
			"because the approval was for the bytes that just failed. " +
			fmt.Sprintf("Propose it with \"replaces\": %d, so the reviewer sees only what changed.\n", run.ID))
	}
	if err := d.notifier.EnqueuePrompt(ctx, run.VesselName, run.SessionKey, b.String(), DecisionSource); err != nil {
		slog.WarnContext(ctx, "run: acknowledge completion to session failed",
			"run", run.ID, "vessel", run.VesselName, "err", err)
	}
}

// outputTail returns at most maxBytes of the end of a run's recorded output, cut at a line start
// when one is near; "" when it has none or cannot be read.
func (d *Decider) outputTail(ctx context.Context, id int64, maxBytes int) string {
	text, err := d.store.Log(ctx, id, 0)
	if err != nil {
		slog.WarnContext(ctx, "run: read output for the completion turn failed", "run", id, "err", err)
		return ""
	}
	return TailOutput(text, maxBytes)
}

// TailOutput keeps the last maxBytes of text, starting on a whole line and a whole rune.
func TailOutput(text string, maxBytes int) string {
	if len(text) <= maxBytes {
		return text
	}
	text = text[len(text)-maxBytes:]
	if i := strings.IndexByte(text, '\n'); i >= 0 && i < maxBytes/4 {
		return text[i+1:]
	}
	return strings.ToValidUTF8(text, "")
}

// buildApprovalPrompt frames the turn injected when a human approves. It states
// the budget in plain terms, because the agent's next decision is whether to
// trigger now or wait, and a re-run it did not intend to spend is the one
// irreversible thing it can do with a grant.
func buildApprovalPrompt(run *Run, started, uncertain bool) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Run #%d (%s) was approved by %s.\n\n", run.ID, describe(run), run.ApproverEmail)
	fmt.Fprintf(&b, "Granted: %s. Budget: %d run(s)", strings.Join(run.Capabilities, ", "), run.MaxRuns)
	if !uncertain {
		fmt.Fprintf(&b, ", %d already used", run.RunsUsed)
	}
	if run.GrantExpiresAt != nil {
		fmt.Fprintf(&b, "; the window closes at %s", run.GrantExpiresAt.UTC().Format(time.RFC3339))
	}
	b.WriteString(".\n\n")
	switch {
	case started:
		b.WriteString("It is already running — the approver used \"Approve & run\". Wait for the completion turn, " +
			"then read the log and report what changed.\n")
	case uncertain:
		b.WriteString("The approver used \"Approve & run\", and whether it ran is unknown: its pod may have " +
			"executed it. Read the run's status (GET /agent/run/status) and its log before starting it again.\n")
	default:
		fmt.Fprintf(&b, "Nothing has run yet. Trigger it with:\n\n"+
			"    curl -fsS -X POST \"${POSEIDON_GATEWAY_URL}/agent/run/start\" \\\n"+
			"      -H \"Authorization: Bearer ${POSEIDON_AUTH_TOKEN}\" \\\n"+
			"      -H \"X-Poseidon-Vessel: ${POSEIDON_VESSEL_NAME}\" \\\n"+
			"      -H 'Content-Type: application/json' -d '{\"runId\": %d}'\n\n", run.ID)
		b.WriteString("The approval is bound to this script's hash, so do not edit the file first — an edit means a " +
			"new proposal and a new review.\n")
	}
	return b.String()
}

// buildRejectionPrompt frames the turn injected when a human declines, steering
// the agent to fix or ask rather than re-propose the same bytes.
func buildRejectionPrompt(run *Run) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Run #%d (%s) was rejected by %s. Nothing ran, and this run can never run.\n\n",
		run.ID, describe(run), run.ApproverEmail)
	if reason := strings.TrimSpace(run.RejectReason); reason != "" {
		fmt.Fprintf(&b, "Their reason: %s\n\n", reason)
	}
	b.WriteString("Address the reason before proposing anything again. If the objection is to what the script does, " +
		"a corrected script is a NEW proposal (new hash, new review) — that is the intended path, not a retry. " +
		"If the objection is to the approach, ask the human rather than guessing at a variant they will also reject.\n")
	return b.String()
}

// describe renders a run's human label for a prompt line.
func describe(run *Run) string {
	if s := strings.TrimSpace(run.Slug); s != "" {
		return s
	}
	if i := strings.TrimSpace(run.Intent); i != "" {
		return runspecTruncate(i, 60)
	}
	return fmt.Sprintf("run %d", run.ID)
}

func runspecTruncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}

// notFoundOr maps a store error onto the right HTTP shape.
func notFoundOr(err error, msg string) *moduleapi.HTTPError {
	if errors.Is(err, ErrNotFound) {
		return &moduleapi.HTTPError{Status: http.StatusNotFound, Code: "not_found", Message: "run not found"}
	}
	return &moduleapi.HTTPError{Status: http.StatusInternalServerError, Code: codeInternal, Message: msg}
}

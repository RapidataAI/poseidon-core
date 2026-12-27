package runs

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/RapidataAI/poseidon-core/pkg/accessaudit"
	"github.com/RapidataAI/poseidon-core/pkg/ctxutil"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
	"github.com/RapidataAI/poseidon-core/pkg/runspec"
	"github.com/RapidataAI/poseidon-core/pkg/writerunsapi"
)

type transitionFunc = func(context.Context, writerunsapi.RunTransition)

const (
	// transitionTimeout bounds one subscriber's delivery of one transition.
	transitionTimeout = time.Minute
	// gateTimeout bounds one gate's answer; a gate that has not answered by then refuses.
	gateTimeout = 10 * time.Second
)

// hooks holds what other modules register through the Service until the host seals it at boot.
type hooks struct {
	mu          sync.RWMutex
	sealed      bool
	transitions []hook[transitionFunc]
	gates       []hook[writerunsapi.RunGate]
}

type hook[F any] struct {
	moduleID string
	fn       F
	closed   bool
}

func addHook[F any](h *hooks, list *[]hook[F], moduleID string, fn F) {
	if moduleID == "" {
		panic("write-runs: a run hook needs the registering module's id")
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.sealed {
		panic("write-runs: module " + moduleID + " registered a run hook after boot; register in Provision")
	}
	*list = append(*list, hook[F]{moduleID: moduleID, fn: fn})
}

func dropFailedHooks[F any](list []hook[F], failed map[string]bool) []hook[F] {
	return slices.DeleteFunc(list, func(h hook[F]) bool { return failed[h.moduleID] })
}

func (h *hooks) seal(failedModules []string) {
	failed := map[string]bool{}
	for _, id := range failedModules {
		failed[id] = true
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.transitions = dropFailedHooks(h.transitions, failed)
	for i, g := range h.gates {
		if failed[g.moduleID] && !g.closed {
			h.gates[i].closed = true
			slog.Error("run: a failed module's approval gate now refuses every run", "module", g.moduleID)
			h.gates[i].fn = refuseForFailedModule(g.moduleID)
		}
	}
	h.sealed = true
}

// refuseForFailedModule keeps a failed module's gate closed: dropping it would let every run through unchecked.
func refuseForFailedModule(moduleID string) writerunsapi.RunGate {
	return func(context.Context, writerunsapi.RunView, moduleapi.Person, writerunsapi.GatePhase) error {
		return errors.New("module " + moduleID + " failed to start, so its approval gate refuses every run until " +
			"the gateway restarts with it healthy or it is disabled")
	}
}

func (h *hooks) registered() ([]hook[transitionFunc], []hook[writerunsapi.RunGate]) {
	h.mu.RLock()
	defer h.mu.RUnlock()
	return slices.Clone(h.transitions), slices.Clone(h.gates)
}

// transitioned reports run's committed transition to the audit log and every OnTransition subscriber;
// actor names who made it as the run's trail does, "" when the runner did.
func (d *Decider) transitioned(ctx context.Context, run *Run, actor string) {
	auditTransition(ctx, run, actor)
	subscribers, _ := d.hooks.registered()
	if len(subscribers) == 0 {
		return
	}
	t := writerunsapi.RunTransition{
		ID: run.ID, Status: run.Status, ApprovalHash: run.SHA256, AuthorID: run.AuthorID, ApproverID: run.ApproverID,
		Vessel: run.VesselName, At: run.UpdatedAt.UTC(),
	}
	detached := ctxutil.WithoutValues(context.WithoutCancel(ctx))
	for _, sub := range subscribers {
		own := t
		own.Capabilities, own.ExitCode = slices.Clone(run.Capabilities), clonePtr(run.ExitCode)
		go deliverTransition(detached, sub.fn, own)
	}
}

var auditEvents = map[string]string{
	runspec.StatusProposed: accessaudit.EventRunProposed, runspec.StatusApproved: accessaudit.EventRunApproved,
	runspec.StatusRejected: accessaudit.EventRunRejected, runspec.StatusRunning: accessaudit.EventRunStarted,
	runspec.StatusSucceeded: accessaudit.EventRunFinished, runspec.StatusFailed: accessaudit.EventRunFinished,
	runspec.StatusExpired: accessaudit.EventRunExpired, runspec.StatusWithdrawn: accessaudit.EventRunWithdrawn,
}

func auditTransition(ctx context.Context, run *Run, actor string) {
	attrs := []slog.Attr{
		slog.Int64(accessaudit.KeyRunID, run.ID), slog.String(accessaudit.KeyStatus, run.Status),
		slog.String(accessaudit.KeyVessel, run.VesselName), slog.String(accessaudit.KeyAuthor, run.AuthorID),
		slog.String(accessaudit.KeyApprovalHash, run.SHA256),
		slog.String(accessaudit.KeyCapabilities, strings.Join(run.Capabilities, ",")),
	}
	if run.ApproverID != "" {
		attrs = append(attrs, slog.String(accessaudit.KeyApprover, run.ApproverID))
	}
	if actor != "" {
		attrs = append(attrs, slog.String(accessaudit.KeyActor, actor))
	}
	if run.ExitCode != nil {
		attrs = append(attrs, slog.Int(accessaudit.KeyExitCode, *run.ExitCode))
	}
	accessaudit.Emit(ctx, "write run "+run.Status, auditEvents[run.Status], attrs...)
}

func deliverTransition(ctx context.Context, fn transitionFunc, t writerunsapi.RunTransition) {
	ctx, cancel := context.WithTimeout(ctx, transitionTimeout)
	defer cancel()
	defer func() {
		if r := recover(); r != nil {
			slog.ErrorContext(ctx, "run: a transition subscriber panicked", "run", t.ID, "status", t.Status, "panic", r)
		}
	}()
	fn(ctx, t)
}

// consultGates refuses actor's decision on run when any gate does; view is what the gates see.
func (d *Decider) consultGates(
	ctx context.Context, view writerunsapi.RunView, actor moduleapi.Person, phase writerunsapi.GatePhase,
) *moduleapi.HTTPError {
	_, gates := d.hooks.registered()
	for _, gate := range gates {
		if err := askGate(ctx, gate.fn, copyRunView(view), actor, phase); err != nil {
			slog.InfoContext(ctx, "run: a gate refused", "run", view.ID, "phase", phase, "actor", actor.ID,
				"module", gate.moduleID, "err", err)
			return &moduleapi.HTTPError{Status: http.StatusForbidden, Code: "gate", Message: err.Error()}
		}
	}
	return nil
}

var gatePastTense = map[writerunsapi.GatePhase]string{
	writerunsapi.GateApprove: "approved", writerunsapi.GateStart: "started",
}

func askGate(
	ctx context.Context, gate writerunsapi.RunGate, view writerunsapi.RunView, actor moduleapi.Person,
	phase writerunsapi.GatePhase,
) error {
	ctx, cancel := context.WithTimeout(ctxutil.WithoutValues(ctx), gateTimeout)
	defer cancel()
	failed := errors.New("an approval gate failed, so this run cannot be " + gatePastTense[phase] + " now")
	answer := make(chan error, 1)
	go func() {
		defer func() {
			if r := recover(); r != nil {
				slog.ErrorContext(ctx, "run: a gate panicked", "run", view.ID, "phase", phase, "panic", r)
				answer <- failed
			}
		}()
		err := gate(ctx, view, actor, phase)
		if err != nil && err.Error() == "" {
			err = errors.New("an approval gate refused this run")
		}
		answer <- err
	}()
	select {
	case err := <-answer:
		return err
	case <-ctx.Done():
		slog.WarnContext(ctx, "run: a gate did not answer in time", "run", view.ID, "phase", phase)
		return failed
	}
}

// Service is the writerunsapi.Runs the module offers: reads, and decisions made for a person another
// module identified, under the dashboard's checks.
type Service struct {
	d *Decider
}

var _ writerunsapi.Runs = (*Service)(nil)

// NewService serves d to other modules.
func NewService(d *Decider) *Service { return &Service{d: d} }

// Get implements writerunsapi.Runs.
func (s *Service) Get(ctx context.Context, id int64) (writerunsapi.RunView, error) {
	run, err := s.d.store.Get(ctx, id)
	if errors.Is(err, ErrNotFound) {
		return writerunsapi.RunView{}, writerunsapi.ErrRunNotFound
	}
	if err != nil {
		return writerunsapi.RunView{}, err
	}
	return run.View(true), nil
}

// List implements writerunsapi.Runs.
func (s *Service) List(ctx context.Context, f writerunsapi.RunFilter) ([]writerunsapi.RunView, error) {
	list, err := s.d.store.Page(ctx, f)
	if err != nil {
		return nil, err
	}
	out := make([]writerunsapi.RunView, 0, len(list))
	for _, run := range list {
		out = append(out, run.View(false))
	}
	return out, nil
}

// Approve implements writerunsapi.Runs.
func (s *Service) Approve(
	ctx context.Context, id int64, approver moduleapi.Person, approvalHash string, startNow bool,
) (writerunsapi.RunView, error) {
	if approvalHash == "" {
		return writerunsapi.RunView{}, &moduleapi.HTTPError{Status: http.StatusBadRequest, Code: "approval_hash",
			Message: "an approval names the approval hash its approver reviewed"}
	}
	if herr := s.refusePaused(ctx, approver); herr != nil {
		return writerunsapi.RunView{}, herr
	}
	run, herr := s.d.Approve(ctx, id, ApproveRequest{Approver: approver, StartNow: startNow, SHA256: approvalHash})
	return viewAndError(run, herr)
}

// Reject implements writerunsapi.Runs.
func (s *Service) Reject(
	ctx context.Context, id int64, approver moduleapi.Person, reason string,
) (writerunsapi.RunView, error) {
	if herr := s.refusePaused(ctx, approver); herr != nil {
		return writerunsapi.RunView{}, herr
	}
	run, herr := s.d.Reject(ctx, id, approver, reason)
	return viewAndError(run, herr)
}

// OnTransition implements writerunsapi.Runs.
func (s *Service) OnTransition(moduleID string, fn transitionFunc) {
	if fn != nil {
		addHook(&s.d.hooks, &s.d.hooks.transitions, moduleID, fn)
	}
}

// Gate implements writerunsapi.Runs.
func (s *Service) Gate(moduleID string, fn writerunsapi.RunGate) {
	if fn != nil {
		addHook(&s.d.hooks, &s.d.hooks.gates, moduleID, fn)
	}
}

// Seal drops failed modules' transition subscribers, closes their gates and refuses every later registration.
func (s *Service) Seal(failedModules ...string) { s.d.hooks.seal(failedModules) }

// refusePaused is the maintenance check the dashboard's middleware makes for its own routes.
func (s *Service) refusePaused(ctx context.Context, p moduleapi.Person) *moduleapi.HTTPError {
	if s.d.policy == nil {
		return nil
	}
	if err := s.d.policy.Paused(ctx, p.ID); err != nil {
		return &moduleapi.HTTPError{Status: http.StatusServiceUnavailable, Code: "maintenance", Message: err.Error()}
	}
	return nil
}

func viewAndError(run *Run, herr *moduleapi.HTTPError) (writerunsapi.RunView, error) {
	var view writerunsapi.RunView
	if run != nil {
		view = run.View(true)
	}
	if herr != nil {
		return view, herr
	}
	return view, nil
}

// copyRunView gives each callback its own slices and pointers, so one gate can't change what the next one sees.
func copyRunView(v writerunsapi.RunView) writerunsapi.RunView {
	v.Args, v.Capabilities = slices.Clone(v.Args), slices.Clone(v.Capabilities)
	v.AccessGrants = slices.Clone(v.AccessGrants)
	for i, g := range v.AccessGrants {
		v.AccessGrants[i].Spec, v.AccessGrants[i].Meta = slices.Clone(g.Spec), slices.Clone(g.Meta)
	}
	v.ApprovedAt, v.GrantExpiresAt = clonePtr(v.ApprovedAt), clonePtr(v.GrantExpiresAt)
	v.StartedAt, v.FinishedAt, v.ExitCode = clonePtr(v.StartedAt), clonePtr(v.FinishedAt), clonePtr(v.ExitCode)
	return v
}

func clonePtr[T any](p *T) *T {
	if p == nil {
		return nil
	}
	c := *p
	return &c
}

// View is run as writerunsapi hands it to other modules; withScript adds Script and Args.
func (r *Run) View(withScript bool) writerunsapi.RunView {
	v := writerunsapi.RunView{
		ID: r.ID, Vessel: r.VesselName, SessionKey: r.SessionKey, AuthorID: r.AuthorID, AuthorEmail: r.AuthorEmail,
		Slug: r.Slug, Intent: r.Intent, BlastRadius: r.BlastRadius, ApprovalHash: r.SHA256,
		Capabilities: r.Capabilities, AccessGrants: r.AccessGrants, Status: r.Status,
		ApproverID: r.ApproverID, ApproverEmail: r.ApproverEmail, RejectReason: r.RejectReason,
		MaxRuns: r.MaxRuns, RunsUsed: r.RunsUsed, CreatedAt: r.CreatedAt, ApprovedAt: r.ApprovedAt,
		GrantExpiresAt: r.GrantExpiresAt, StartedAt: r.StartedAt, FinishedAt: r.FinishedAt, ExitCode: r.ExitCode,
	}
	if withScript {
		v.Script, v.Args = r.Script, r.Args
	}
	return v
}

package runs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/RapidataAI/poseidon-core/gateway/modules/write-runs/sqlc"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
	"github.com/RapidataAI/poseidon-core/pkg/runspec"
	"github.com/RapidataAI/poseidon-core/pkg/writerunsapi"
)

// Grant defaults and ceilings. The default is deliberately the narrowest thing
// that still delivers the intended ergonomics — approve once, then say
// "run it" — and the ceiling is what an approver may widen to at approval time.
//
// Why a ceiling at all: "run it" carries no authority of its own, it is a
// trigger. The worst an agent can do with an unlimited supply of them is
// re-execute bytes a human already read, at most MaxRuns times, until the TTL
// expires. That bound is what makes the ergonomics defensible, so it has to be
// small and it has to be enforced server-side.
const (
	DefaultGrantTTL = 30 * time.Minute
	MaxGrantTTL     = 8 * time.Hour
	DefaultMaxRuns  = 1
	MaxMaxRuns      = 5

	// ProposalTTL is how long an undecided proposal stays actionable. Past it the
	// sweeper expires it, so a card stops flagging "needs you" for a repair whose
	// moment has passed — and so the agent is told, rather than waiting forever.
	ProposalTTL = 24 * time.Hour

	// defaultListLimit caps the audit feed read.
	defaultListLimit = 200
	// defaultLogLimit caps how many log chunks one run's view returns.
	defaultLogLimit = 5000
)

// ErrNotFound is returned when an id resolves to no run.
var ErrNotFound = errors.New("runs: not found")

// oneRunningIndex is the unique index that keeps one running execution per vessel.
const oneRunningIndex = "agent_runs_one_running_per_vessel"

// ErrAlreadyRunning is a start refused because another execution of the vessel is running.
var ErrAlreadyRunning = errors.New("runs: another execution of this vessel is running")

// Run is one proposed/approved/executed script — the domain view of an
// agent_runs row.
type Run struct {
	ID          int64
	VesselName  string
	SessionKey  string
	AuthorID    string
	AuthorEmail string
	Slug        string
	Intent      string
	BlastRadius string
	Script      string
	Args        []string
	SHA256      string
	// Capabilities is the granted set once approved, the proposed set before.
	Capabilities []string
	// AccessGrants are the provider-owned grants the run declared, covered by SHA256.
	AccessGrants []runspec.AccessGrant
	// AccessGrantsErr is non-nil when stored grant JSON failed to decode; Approve/Claim fail closed.
	AccessGrantsErr error
	DryRunOutput    string
	Status          string
	ApproverID      string
	ApproverEmail   string
	ApprovedAt      *time.Time
	GrantExpiresAt  *time.Time
	MaxRuns         int
	RunsUsed        int
	RejectReason    string
	TimeoutSeconds  int
	StartedAt       *time.Time
	// ClaimedAt is when a runner collected this execution's script and
	// credentials. Nil on a started run means no runner has picked it up yet;
	// the start path resets it so a re-run is claimable again.
	ClaimedAt *time.Time
	// HeartbeatAt is the runner's last "still executing" report for this
	// execution. Nil means none yet, or a runner that never heartbeats.
	HeartbeatAt *time.Time
	// PodName is the run pod whose runner token alone may claim and report this execution; nil when
	// the vessel's own runner sidecar executes it.
	PodName    *string
	PodAttempt int
	FinishedAt *time.Time
	ExitCode   *int
	CreatedAt  time.Time
	UpdatedAt  time.Time
	// ReplacesID is the run this one corrects, 0 for none.
	ReplacesID int64
}

// Event is one audit/log record.
type Event struct {
	ID       int64
	RunID    int64
	Seq      int
	Kind     string
	Actor    string
	Stream   string
	Body     string
	ExitCode *int
	At       time.Time
}

// Refs parses the run's stored capability strings back into refs. A stored
// string that no longer parses (a capability removed from the registry after the
// run was recorded) is skipped rather than failing the read — the audit record
// must stay readable even when the code has moved on.
func (r *Run) Refs(reg *Registry) []Ref {
	out := make([]Ref, 0, len(r.Capabilities))
	for _, s := range r.Capabilities {
		if ref, err := reg.ParseCapability(s); err == nil {
			out = append(out, ref)
		}
	}
	return out
}

// Runnable reports whether the grant currently permits an execution: approved
// (or finished, for a re-run) with budget left and TTL intact. This is the
// read-side mirror of the StartAgentRun WHERE clause; the atomic one in SQL is
// the authority, this one is for rendering a button and for a fast 409.
func (r *Run) Runnable(now time.Time) bool {
	switch r.Status {
	case runspec.StatusApproved, runspec.StatusSucceeded, runspec.StatusFailed:
	default:
		return false
	}
	if r.RunsUsed >= r.MaxRuns {
		return false
	}
	return r.GrantExpiresAt != nil && r.GrantExpiresAt.After(now)
}

// Store is the data-access layer over write_runs.agent_runs / agent_run_events.
type Store struct {
	pool *pgxpool.Pool
	q    *sqlc.Queries
}

// New builds a Store over the module's pool.
func New(pool *pgxpool.Pool) *Store {
	return &Store{pool: pool, q: sqlc.New(pool)}
}

// Proposal is the input to Propose — everything the agent registers, already
// validated by the caller.
type Proposal struct {
	VesselName     string
	SessionKey     string
	AuthorID       string
	AuthorEmail    string
	Slug           string
	Intent         string
	BlastRadius    string
	Script         string
	Args           []string
	Capabilities   []Ref
	AccessGrants   []runspec.AccessGrant
	DryRunOutput   string
	TimeoutSeconds int
	ReplacesID     int64
}

// Propose registers a proposal and records the opening audit event. The row it
// creates confers nothing: status is 'proposed' and the grant columns are empty
// until a human approves.
func (s *Store) Propose(ctx context.Context, p Proposal) (*Run, error) {
	timeout := p.TimeoutSeconds
	if timeout <= 0 {
		timeout = runspec.DefaultTimeoutSeconds
	}
	sha, err := runspec.ApprovalHash(p.Script, p.Args, p.AccessGrants)
	if err != nil {
		return nil, fmt.Errorf("hash access grants: %w", err)
	}
	grantsJSON, err := runspec.MarshalNoEscape(nonNilGrants(p.AccessGrants))
	if err != nil {
		return nil, fmt.Errorf("encode access grants: %w", err)
	}
	var replaces *int64
	if p.ReplacesID != 0 {
		replaces = &p.ReplacesID
	}
	row, err := s.q.InsertAgentRun(ctx, sqlc.InsertAgentRunParams{
		VesselName:     p.VesselName,
		SessionKey:     p.SessionKey,
		AuthorEmail:    moduleapi.NormalizeEmail(p.AuthorEmail),
		AuthorID:       p.AuthorID,
		Slug:           p.Slug,
		Intent:         p.Intent,
		BlastRadius:    p.BlastRadius,
		Script:         p.Script,
		Args:           nonNilArgs(p.Args),
		ScriptSha256:   sha,
		Capabilities:   Strings(p.Capabilities),
		DryRunOutput:   p.DryRunOutput,
		TimeoutSeconds: int32(timeout),
		AccessGrants:   grantsJSON,
		ReplacesID:     replaces,
	})
	if err != nil {
		return nil, fmt.Errorf("insert run: %w", err)
	}
	run := toRun(row)
	// The proposal event names the vessel as the actor: the agent asked, and the
	// audit trail should never read as though a human did.
	s.appendEvent(ctx, run.ID, runspec.EventProposed, p.VesselName, "", p.Intent, nil)
	return run, nil
}

// Get reads one run by id.
func (s *Store) Get(ctx context.Context, id int64) (*Run, error) {
	row, err := s.q.GetAgentRun(ctx, id)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	return toRun(row), nil
}

// ApprovalTerms are the grant's shape, as the approver set it.
type ApprovalTerms struct {
	ApproverID    string
	ApproverEmail string
	TTL           time.Duration
	MaxRuns       int
	// Capabilities, when non-empty, narrows the granted set. It must be a subset
	// of what was proposed — validated by the caller (the Decider), because
	// widening would grant power over bytes reviewed under a smaller ask.
	Capabilities []Ref
}

// Approve creates the grant. Guarded in SQL on status='proposed', so a second
// approver cannot re-approve or widen an already-decided run; a nil-error return
// with ErrNotFound means exactly that race.
func (s *Store) Approve(ctx context.Context, id int64, terms ApprovalTerms) (*Run, error) {
	existing, err := s.Get(ctx, id)
	if err != nil {
		return nil, err
	}
	ttl := terms.TTL
	if ttl <= 0 {
		ttl = DefaultGrantTTL
	}
	if ttl > MaxGrantTTL {
		ttl = MaxGrantTTL
	}
	maxRuns := terms.MaxRuns
	if maxRuns <= 0 {
		maxRuns = DefaultMaxRuns
	}
	if maxRuns > MaxMaxRuns {
		maxRuns = MaxMaxRuns
	}
	caps := existing.Capabilities
	if len(terms.Capabilities) > 0 {
		caps = Strings(terms.Capabilities)
	}
	row, err := s.q.ApproveAgentRun(ctx, sqlc.ApproveAgentRunParams{
		ID:             id,
		ApproverEmail:  moduleapi.NormalizeEmail(terms.ApproverEmail),
		ApproverID:     terms.ApproverID,
		GrantExpiresAt: timestamptz(time.Now().Add(ttl)),
		MaxRuns:        int32(maxRuns),
		Capabilities:   caps,
	})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	run := toRun(row)
	s.appendEvent(ctx, id, runspec.EventApproved, terms.ApproverEmail, "",
		fmt.Sprintf("capabilities=%s ttl=%s maxRuns=%d sha256=%s",
			strings.Join(run.Capabilities, ","), ttl, maxRuns, run.SHA256), nil)
	return run, nil
}

// Reject declines a proposal with a reason that is delivered back into the
// session. Terminal — there is no rejected → approved path.
func (s *Store) Reject(ctx context.Context, id int64, approver moduleapi.Person, reason string) (*Run, error) {
	approverEmail := approver.Email
	row, err := s.q.RejectAgentRun(ctx, sqlc.RejectAgentRunParams{
		ID:            id,
		ApproverID:    approver.ID,
		ApproverEmail: moduleapi.NormalizeEmail(approverEmail),
		RejectReason:  reason,
	})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	s.appendEvent(ctx, id, runspec.EventRejected, approverEmail, "", reason, nil)
	return toRun(row), nil
}

// Withdraw retires vessel's own run before it executes, an unspent grant included; ErrNotFound when
// the run is another vessel's or no longer proposed or approved.
func (s *Store) Withdraw(ctx context.Context, id int64, vessel, reason string) (*Run, error) {
	row, err := s.q.WithdrawAgentRun(ctx, sqlc.WithdrawAgentRunParams{ID: id, VesselName: vessel, RejectReason: reason})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	s.appendEvent(ctx, id, runspec.EventWithdrawn, vessel, "", reason, nil)
	return toRun(row), nil
}

// Start spends one unit of the grant and moves the run to 'running'. Every gate
// (status, budget, TTL) is in the SQL statement, so concurrent starts cannot
// both consume the last run and no start can slip past an expiry that happened
// between a read and a write.
//
// ErrNotFound here means "not startable", which the caller renders as 409 — the
// run may not exist, may never have been approved, may be out of budget, or may
// have expired. The caller re-reads the row to say which. inPod records the attempt's run pod.
func (s *Store) Start(ctx context.Context, id int64, actor string, inPod bool) (*Run, error) {
	row, err := s.q.StartAgentRun(ctx, sqlc.StartAgentRunParams{ID: id, InPod: inPod})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, ErrNotFound
		}
		if pgErr, ok := errors.AsType[*pgconn.PgError](err); ok && pgErr.ConstraintName == oneRunningIndex {
			return nil, ErrAlreadyRunning
		}
		return nil, err
	}
	run := toRun(row)
	s.appendEvent(ctx, id, runspec.EventStarted, actor, "",
		fmt.Sprintf("run %d/%d", run.RunsUsed, run.MaxRuns), nil)
	return run, nil
}

// AppendLog records one streamed output chunk.
func (s *Store) AppendLog(ctx context.Context, id int64, stream, body string) error {
	_, err := s.q.InsertAgentRunEvent(ctx, sqlc.InsertAgentRunEventParams{
		RunID:  id,
		Kind:   runspec.EventLog,
		Actor:  "runner",
		Stream: stream,
		Body:   body,
	})
	return err
}

// Finish closes an execution with the runner's exit code. Guarded on 'running',
// so a duplicate report from a retrying runner is a no-op rather than a second
// terminal transition.
func (s *Store) Finish(ctx context.Context, id int64, exitCode int) (*Run, error) {
	return s.finish(ctx, sqlc.FinishAgentRunParams{ID: id}, exitCode)
}

// FinishFrom is Finish for a runner's report: only while the run is still recorded in pod (nil for a
// vessel's sidecar), so an earlier attempt's pod cannot close a later one.
func (s *Store) FinishFrom(ctx context.Context, id int64, pod *string, exitCode int) (*Run, error) {
	return s.finish(ctx, sqlc.FinishAgentRunParams{ID: id, CheckPod: true, PodName: pod}, exitCode)
}

func (s *Store) finish(ctx context.Context, arg sqlc.FinishAgentRunParams, exitCode int) (*Run, error) {
	id := arg.ID
	arg.Status = runspec.StatusSucceeded
	if exitCode != 0 {
		arg.Status = runspec.StatusFailed
	}
	code := int32(exitCode)
	arg.ExitCode = &code
	row, err := s.q.FinishAgentRun(ctx, arg)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	s.appendEvent(ctx, id, runspec.EventFinished, "runner", "",
		fmt.Sprintf("exit %d", exitCode), &code)
	return toRun(row), nil
}

// Expire retires one grant whose window has closed.
func (s *Store) Expire(ctx context.Context, id int64) (*Run, error) {
	row, err := s.q.ExpireAgentRun(ctx, id)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	s.appendEvent(ctx, id, runspec.EventExpired, "gateway", "", "grant window closed", nil)
	return toRun(row), nil
}

// ExpireStale sweeps grants past their TTL or budget and proposals nobody
// decided within ProposalTTL, returning what it retired so the caller can tell
// each vessel its window closed.
func (s *Store) ExpireStale(ctx context.Context) ([]*Run, error) {
	rows, err := s.q.ExpireStaleAgentRuns(ctx, interval(ProposalTTL))
	if err != nil {
		return nil, err
	}
	out := make([]*Run, 0, len(rows))
	for _, row := range rows {
		run := toRun(row)
		s.appendEvent(ctx, run.ID, runspec.EventExpired, "gateway", "", "grant window closed", nil)
		out = append(out, run)
	}
	return out, nil
}

// List returns the team-wide audit feed, newest first.
func (s *Store) List(ctx context.Context, limit int) ([]*Run, error) {
	if limit <= 0 || limit > defaultListLimit {
		limit = defaultListLimit
	}
	rows, err := s.q.ListAgentRuns(ctx, int32(limit))
	if err != nil {
		return nil, err
	}
	return toRuns(rows), nil
}

// Page lists runs matching filter, newest first; the write-runs.runs service's List.
func (s *Store) Page(ctx context.Context, f writerunsapi.RunFilter) ([]*Run, error) {
	if f.Limit <= 0 || f.Limit > defaultListLimit {
		f.Limit = defaultListLimit
	}
	rows, err := s.q.ListAgentRunsPage(ctx, sqlc.ListAgentRunsPageParams{
		VesselName: f.Vessel, Status: f.Status, BeforeID: f.Before, RowLimit: int32(f.Limit),
	})
	if err != nil {
		return nil, err
	}
	return toRuns(rows), nil
}

// CountProposed counts the proposals waiting for a decision, and how many authorID authored.
func (s *Store) CountProposed(ctx context.Context, authorID string) (proposed, mine int, err error) {
	row, err := s.q.CountProposedAgentRuns(ctx, authorID)
	return int(row.Proposed), int(row.Mine), err
}

// ListForVessel returns one session's runs, newest first.
func (s *Store) ListForVessel(ctx context.Context, vessel string, limit int) ([]*Run, error) {
	if limit <= 0 || limit > defaultListLimit {
		limit = defaultListLimit
	}
	rows, err := s.q.ListAgentRunsForVessel(ctx, sqlc.ListAgentRunsForVesselParams{
		VesselName: vessel,
		Limit:      int32(limit),
	})
	if err != nil {
		return nil, err
	}
	return toRuns(rows), nil
}

// PendingForVessels returns the proposals awaiting a human across a page of
// board cards — one query instead of one per card.
func (s *Store) PendingForVessels(ctx context.Context, vessels []string) (map[string][]*Run, error) {
	if len(vessels) == 0 {
		return nil, nil
	}
	rows, err := s.q.ListPendingAgentRunsForVessels(ctx, vessels)
	if err != nil {
		return nil, err
	}
	out := map[string][]*Run{}
	for _, row := range rows {
		run := toRun(row)
		out[run.VesselName] = append(out[run.VesselName], run)
	}
	return out, nil
}

// ClaimNext hands out the vessel's next started-but-unclaimed execution,
// consuming the claim in the same atomic statement — the same started run can
// never be handed to a runner twice. ErrNotFound means there is nothing
// (unclaimed) to do, which the claim endpoint renders as 204.
//
// This is what makes execution at-most-once: a run whose completion report
// never lands stays 'running' but claimed, so a later claim gets nothing and
// the sweeper fails the run, instead of the script being executed again.
func (s *Store) ClaimNext(ctx context.Context, vessel string) (*Run, error) {
	row, err := s.q.ClaimNextAgentRunForVessel(ctx, vessel)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	return toRun(row), nil
}

// Claim is ClaimNext for one specific run id — the targeted claim a dispatch
// nudge names. Same consuming semantics; ErrNotFound covers "not running",
// "already claimed", "not this vessel's run" and "not this pod's" (pod is nil for
// a vessel's sidecar) alike, and the caller re-reads the row to say which.
func (s *Store) Claim(ctx context.Context, id int64, vessel string, pod *string) (*Run, error) {
	row, err := s.q.ClaimAgentRun(ctx, sqlc.ClaimAgentRunParams{ID: id, VesselName: vessel, PodName: pod})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	return toRun(row), nil
}

// FailUnlaunched fails every started execution no runner sidecar claimed and no pod was recorded for.
func (s *Store) FailUnlaunched(ctx context.Context) ([]*Run, error) {
	rows, err := s.q.FailUnlaunchedAgentRuns(ctx)
	return toRuns(rows), err
}

// RunningInPods is every execution running in a run pod that started over olderThan ago, so its pod exists.
func (s *Store) RunningInPods(ctx context.Context, olderThan time.Duration) ([]*Run, error) {
	rows, err := s.q.ListAgentRunsRunningInPods(ctx, int32(olderThan.Seconds()))
	return toRuns(rows), err
}

// Refund fails an execution no runner claimed, still recorded in pod, and gives its unit back;
// ErrNotFound once it was claimed or moved on.
func (s *Store) Refund(ctx context.Context, id int64, pod *string, exitCode int) (*Run, error) {
	return s.refund(ctx, id, pod, false, 0, exitCode)
}

// RefundAttempt is Refund guarded additionally on pod_attempt so racing sidecar requests cannot
// refund a restarted attempt N+1.
func (s *Store) RefundAttempt(ctx context.Context, id int64, pod *string, attempt, exitCode int) (*Run, error) {
	return s.refund(ctx, id, pod, true, attempt, exitCode)
}

func (s *Store) refund(
	ctx context.Context, id int64, pod *string, checkAttempt bool, attempt, exitCode int,
) (*Run, error) {
	code := int32(exitCode)
	row, err := s.q.RefundAgentRun(ctx, sqlc.RefundAgentRunParams{
		ID:           id,
		ExitCode:     &code,
		PodName:      pod,
		CheckAttempt: checkAttempt,
		PodAttempt:   int32(attempt),
	})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	s.appendEvent(ctx, id, runspec.EventFinished, "gateway", "", fmt.Sprintf("exit %d, unit returned", exitCode), &code)
	return toRun(row), nil
}

// Heartbeat records that the runner is still executing this run. ErrNotFound
// means the run is no longer running, so the runner should stop.
func (s *Store) Heartbeat(ctx context.Context, id int64, pod *string) error {
	_, err := s.q.HeartbeatAgentRun(ctx, sqlc.HeartbeatAgentRunParams{ID: id, PodName: pod})
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrNotFound
	}
	return err
}

// FailStuck fails executions no report will ever close. A heartbeating run fails
// once heartbeatGrace passes without one; a run whose runner never heartbeats
// fails once timeout + grace has passed since its claim, the moment that runner's
// own deadline starts; an unclaimed run fails once claimWindow has passed since
// its start, because no runner came for it. Returns what it failed so the caller
// can tell each session; ClaimedAt says whether a runner ever started it.
func (s *Store) FailStuck(ctx context.Context, grace, heartbeatGrace, claimWindow time.Duration) ([]*Run, error) {
	rows, err := s.q.FailStuckAgentRuns(ctx, sqlc.FailStuckAgentRunsParams{
		HeartbeatGraceSeconds: int32(heartbeatGrace.Seconds()),
		GraceSeconds:          int32(grace.Seconds()),
		ClaimWindowSeconds:    int32(claimWindow.Seconds()),
	})
	if err != nil {
		return nil, err
	}
	out := make([]*Run, 0, len(rows))
	for _, row := range rows {
		run := toRun(row)
		var msg string
		switch {
		case run.ClaimedAt == nil:
			msg = "no runner claimed the run within " + claimWindow.String() + "; the script never started"
		case run.HeartbeatAt != nil:
			msg = "the runner stopped heartbeating for " + heartbeatGrace.String() + "; the runner or its pod is gone"
		default:
			msg = "no completion report arrived within the run's timeout; the runner or its pod is gone"
		}
		s.appendEvent(ctx, run.ID, runspec.EventFinished, "gateway", "stderr", msg, nil)
		out = append(out, run)
	}
	return out, nil
}

// Events returns one run's full trail in order.
func (s *Store) Events(ctx context.Context, id int64, limit int) ([]Event, error) {
	if limit <= 0 || limit > defaultLogLimit {
		limit = defaultLogLimit
	}
	rows, err := s.q.ListAgentRunEvents(ctx, sqlc.ListAgentRunEventsParams{
		RunID: id,
		Limit: int32(limit),
	})
	if err != nil {
		return nil, err
	}
	out := make([]Event, 0, len(rows))
	for _, row := range rows {
		out = append(out, toEvent(row))
	}
	return out, nil
}

// Log reconstructs one run's output from its log events.
func (s *Store) Log(ctx context.Context, id int64, limit int) (string, error) {
	if limit <= 0 || limit > defaultLogLimit {
		limit = defaultLogLimit
	}
	rows, err := s.q.AgentRunLog(ctx, sqlc.AgentRunLogParams{RunID: id, Limit: int32(limit)})
	if err != nil {
		return "", err
	}
	var b strings.Builder
	for _, row := range rows {
		b.WriteString(row.Body)
	}
	return b.String(), nil
}

// appendEvent writes one audit record, best-effort: losing an audit row must not
// fail the transition it describes (the transition itself is already committed
// and is the thing the next read depends on). A lost row is logged by the
// caller's own slog line, and the run's status still tells the story.
func (s *Store) appendEvent(ctx context.Context, id int64, kind, actor, stream, body string, exitCode *int32) {
	_, _ = s.q.InsertAgentRunEvent(ctx, sqlc.InsertAgentRunEventParams{
		RunID:    id,
		Kind:     kind,
		Actor:    actor,
		Stream:   stream,
		Body:     body,
		ExitCode: exitCode,
	})
}

// --- row conversion ---

func toRun(row sqlc.AgentRun) *Run {
	r := &Run{
		ID:             row.ID,
		VesselName:     row.VesselName,
		SessionKey:     row.SessionKey,
		AuthorID:       row.AuthorID,
		AuthorEmail:    row.AuthorEmail,
		Slug:           row.Slug,
		Intent:         row.Intent,
		BlastRadius:    row.BlastRadius,
		Script:         row.Script,
		Args:           row.Args,
		SHA256:         row.ScriptSha256,
		Capabilities:   row.Capabilities,
		DryRunOutput:   row.DryRunOutput,
		Status:         row.Status,
		ApproverID:     row.ApproverID,
		ApproverEmail:  row.ApproverEmail,
		ApprovedAt:     timePtr(row.ApprovedAt),
		GrantExpiresAt: timePtr(row.GrantExpiresAt),
		MaxRuns:        int(row.MaxRuns),
		RunsUsed:       int(row.RunsUsed),
		RejectReason:   row.RejectReason,
		TimeoutSeconds: int(row.TimeoutSeconds),
		StartedAt:      timePtr(row.StartedAt),
		ClaimedAt:      timePtr(row.ClaimedAt),
		HeartbeatAt:    timePtr(row.HeartbeatAt),
		PodName:        row.PodName,
		PodAttempt:     int(row.PodAttempt),
		FinishedAt:     timePtr(row.FinishedAt),
	}
	if row.ReplacesID != nil {
		r.ReplacesID = *row.ReplacesID
	}
	r.AccessGrants, r.AccessGrantsErr = decodeStoredGrants(row.AccessGrants)
	if row.ExitCode != nil {
		code := int(*row.ExitCode)
		r.ExitCode = &code
	}
	if row.CreatedAt.Valid {
		r.CreatedAt = row.CreatedAt.Time
	}
	if row.UpdatedAt.Valid {
		r.UpdatedAt = row.UpdatedAt.Time
	}
	return r
}

func toRuns(rows []sqlc.AgentRun) []*Run {
	out := make([]*Run, 0, len(rows))
	for _, row := range rows {
		out = append(out, toRun(row))
	}
	return out
}

func toEvent(row sqlc.AgentRunEvent) Event {
	e := Event{
		ID:     row.ID,
		RunID:  row.RunID,
		Seq:    int(row.Seq),
		Kind:   row.Kind,
		Actor:  row.Actor,
		Stream: row.Stream,
		Body:   row.Body,
	}
	if row.ExitCode != nil {
		code := int(*row.ExitCode)
		e.ExitCode = &code
	}
	if row.At.Valid {
		e.At = row.At.Time
	}
	return e
}

func timePtr(ts pgtype.Timestamptz) *time.Time {
	if !ts.Valid {
		return nil
	}
	t := ts.Time
	return &t
}

func timestamptz(t time.Time) pgtype.Timestamptz {
	return pgtype.Timestamptz{Time: t, Valid: true}
}

// interval renders a Go duration as a pgtype.Interval in microseconds, which is
// how Postgres stores the sub-day part of an interval.
func interval(d time.Duration) pgtype.Interval {
	return pgtype.Interval{Microseconds: d.Microseconds(), Valid: true}
}

func nonNilGrants(g []runspec.AccessGrant) []runspec.AccessGrant {
	if g == nil {
		return []runspec.AccessGrant{}
	}
	return g
}

// decodeStoredGrants reads stored access_grants JSON; any decode failure fails closed.
func decodeStoredGrants(rawGrants []byte) ([]runspec.AccessGrant, error) {
	if len(rawGrants) == 0 {
		return nil, nil
	}
	var grants []runspec.AccessGrant
	if err := json.Unmarshal(rawGrants, &grants); err != nil {
		return nil, fmt.Errorf("decode stored access_grants: %w", err)
	}
	if len(grants) == 0 {
		return nil, nil
	}
	return grants, nil
}

func nonNilArgs(args []string) []string {
	if args == nil {
		return []string{}
	}
	return args
}

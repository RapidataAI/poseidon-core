package runs

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/RapidataAI/poseidon-core/gateway/modules/write-runs/internal/runstest"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi/moduletest"
	"github.com/RapidataAI/poseidon-core/pkg/runspec"
	"github.com/RapidataAI/poseidon-core/pkg/writerunsapi/providers/k8s"
)

func openTestStore(t *testing.T) *Store {
	t.Helper()
	pool := moduletest.Database(t, runstest.SchemaModule())
	runstest.ResetTables(t, pool)
	return New(pool)
}

func mustApproveRun(t *testing.T, store *Store, p Proposal, terms ApprovalTerms) *Run {
	t.Helper()
	ctx := context.Background()
	run, err := store.Propose(ctx, p)
	if err != nil {
		t.Fatalf("propose: %v", err)
	}
	if terms.ApproverEmail == "" {
		terms.ApproverEmail = "l@example.com"
	}
	if terms.TTL == 0 {
		terms.TTL = time.Hour
	}
	if terms.MaxRuns == 0 {
		terms.MaxRuns = 1
	}
	approved, err := store.Approve(ctx, run.ID, terms)
	if err != nil {
		t.Fatalf("approve: %v", err)
	}
	return approved
}

func mustStartRun(t *testing.T, store *Store, p Proposal, maxRuns int, inPod bool) *Run {
	t.Helper()
	run := mustApproveRun(t, store, p, ApprovalTerms{MaxRuns: maxRuns})
	started, err := store.Start(context.Background(), run.ID, p.VesselName, inPod)
	if err != nil {
		t.Fatalf("start: %v", err)
	}
	return started
}

const testScript = "#!/usr/bin/env bash\nset -euo pipefail\necho replaying\n"

func testRegistry() *Registry {
	r := NewRegistry(nil)
	if err := r.Register("k8s", k8s.New(nil)); err != nil {
		panic(err)
	}
	return r
}

func testProposal(vessel string, caps ...string) Proposal {
	refs, err := testRegistry().ParseCapabilities(caps)
	if err != nil {
		panic(err)
	}
	return Proposal{
		VesselName: vessel,
		AuthorID:   "riley@example.com", AuthorEmail: "Riley@Example.com",
		Slug:         "replay-dlq-0214",
		Intent:       "Replay 812 order events dead-lettered during the 02:14 outage",
		BlastRadius:  "republishes <= 812 messages",
		Script:       testScript,
		Capabilities: refs,
		DryRunOutput: "matched 806 replayable / 6 missing datasetId",
	}
}

// TestProposalConfersNothingIntegration: a registered proposal must grant no
// power at all until a human acts. This is the base case of the whole design.
func TestProposalConfersNothingIntegration(t *testing.T) {
	store := openTestStore(t)
	ctx := context.Background()

	run, err := store.Propose(ctx, testProposal("session-a", "noop"))
	if err != nil {
		t.Fatalf("propose: %v", err)
	}
	if run.Status != runspec.StatusProposed {
		t.Fatalf("status = %q, want proposed", run.Status)
	}
	if run.SHA256 != runspec.Hash(testScript, nil) {
		t.Fatal("the stored hash must be the content address of the script")
	}
	if run.Runnable(time.Now()) {
		t.Fatal("a proposal must not be runnable")
	}
	if run.GrantExpiresAt != nil || run.ApproverEmail != "" {
		t.Fatal("a proposal must carry no grant")
	}
	if run.AuthorEmail != "riley@example.com" {
		t.Fatalf("author email = %q, want it normalized", run.AuthorEmail)
	}

	// A start must fail while unapproved, even though the row exists.
	if _, err := store.Start(ctx, run.ID, "session-a", false); err != ErrNotFound {
		t.Fatalf("start of an unapproved run = %v, want ErrNotFound (not startable)", err)
	}

	// The opening audit event names the vessel, not a human.
	events, err := store.Events(ctx, run.ID, 0)
	if err != nil {
		t.Fatalf("events: %v", err)
	}
	if len(events) != 1 || events[0].Kind != runspec.EventProposed || events[0].Actor != "session-a" {
		t.Fatalf("opening event = %+v, want a 'proposed' event actored by the vessel", events)
	}
}

// TestGrantSpendIntegration walks the budget: an approval permits exactly the
// runs it granted, and re-runs come out of the same budget.
func TestGrantSpendIntegration(t *testing.T) {
	store := openTestStore(t)
	ctx := context.Background()
	run, _ := store.Propose(ctx, testProposal("session-b", "noop"))

	approved, err := store.Approve(ctx, run.ID, ApprovalTerms{
		ApproverID: "riley@example.com", ApproverEmail: "riley@example.com", TTL: time.Hour, MaxRuns: 2,
	})
	if err != nil {
		t.Fatalf("approve: %v", err)
	}
	if approved.Status != runspec.StatusApproved || approved.MaxRuns != 2 || approved.RunsUsed != 0 {
		t.Fatalf("approved = %+v", approved)
	}
	if !approved.Runnable(time.Now()) {
		t.Fatal("an approved grant with budget and TTL must be runnable")
	}

	// First run.
	started, err := store.Start(ctx, run.ID, "riley@example.com", false)
	if err != nil {
		t.Fatalf("first start: %v", err)
	}
	if started.RunsUsed != 1 || started.Status != runspec.StatusRunning {
		t.Fatalf("after first start = %+v", started)
	}
	finished, err := store.Finish(ctx, run.ID, 0)
	if err != nil {
		t.Fatalf("finish: %v", err)
	}
	if finished.Status != runspec.StatusSucceeded {
		t.Fatalf("exit 0 must be succeeded, got %q", finished.Status)
	}

	// Second run comes out of the same budget — this is the "run it again" case.
	second, err := store.Start(ctx, run.ID, "riley@example.com", false)
	if err != nil {
		t.Fatalf("second start: %v", err)
	}
	if second.RunsUsed != 2 {
		t.Fatalf("runsUsed = %d, want 2", second.RunsUsed)
	}
	if _, err := store.Finish(ctx, run.ID, 3); err != nil {
		t.Fatalf("finish 2: %v", err)
	}

	// Third is refused: the budget is spent.
	if _, err := store.Start(ctx, run.ID, "riley@example.com", false); err != ErrNotFound {
		t.Fatalf("a third start = %v, want refusal — the grant allowed 2", err)
	}
	after, _ := store.Get(ctx, run.ID)
	if after.Status != runspec.StatusFailed || after.ExitCode == nil || *after.ExitCode != 3 {
		t.Fatalf("a non-zero exit must be failed with its code, got %+v", after)
	}
	if after.Runnable(time.Now()) {
		t.Fatal("a spent grant must not report runnable")
	}
}

// TestConcurrentStartsCannotOverspendIntegration is the race the atomic UPDATE
// exists for: with maxRuns=1, exactly one of many simultaneous triggers may win.
func TestConcurrentStartsCannotOverspendIntegration(t *testing.T) {
	store := openTestStore(t)
	ctx := context.Background()
	const attempts = 12
	// One grant raced by every start, then one grant per start on one vessel's disk.
	for _, distinct := range []bool{false, true} {
		ids := make([]int64, attempts)
		for i := range ids {
			if i > 0 && !distinct {
				ids[i] = ids[0]
				continue
			}
			ids[i] = mustApproveRun(t, store, testProposal("session-c", "noop"), ApprovalTerms{ApproverID: "riley@example.com", ApproverEmail: "riley@example.com"}).ID
		}
		var wg sync.WaitGroup
		results := make([]error, attempts)
		wg.Add(attempts)
		for i := range attempts {
			go func(i int) {
				defer wg.Done()
				_, results[i] = store.Start(ctx, ids[i], "racer", distinct)
			}(i)
		}
		wg.Wait()

		won := 0
		for _, err := range results {
			switch {
			case err == nil:
				won++
			case distinct && !errors.Is(err, ErrAlreadyRunning):
				t.Errorf("a losing start on one vessel = %v, want ErrAlreadyRunning", err)
			}
		}
		if won != 1 {
			t.Fatalf("distinct=%v: %d/%d concurrent starts succeeded; exactly 1 may win", distinct, won, attempts)
		}
		if _, err := store.pool.Exec(ctx, "UPDATE write_runs.agent_runs SET status = 'failed' WHERE status = 'running'"); err != nil {
			t.Fatal(err)
		}
	}
}

// ageGrant moves a grant's window into the past, standing in for time passing.
// Approve deliberately clamps a non-positive TTL up to the default (so a caller
// cannot accidentally mint a dead grant), which means the only honest way to test
// expiry is to age the row.
func ageGrant(t *testing.T, store *Store, id int64) {
	t.Helper()
	_, err := store.pool.Exec(context.Background(),
		"UPDATE write_runs.agent_runs SET grant_expires_at = now() - interval '1 minute' WHERE id = $1", id)
	if err != nil {
		t.Fatalf("age grant: %v", err)
	}
}

// TestExpiredGrantCannotStartIntegration: the TTL is enforced in the same
// statement as the spend, so no start can slip past an expiry.
func TestExpiredGrantCannotStartIntegration(t *testing.T) {
	store := openTestStore(t)
	ctx := context.Background()
	run := mustApproveRun(t, store, testProposal("session-d", "noop"), ApprovalTerms{
		ApproverID: "riley@example.com", ApproverEmail: "riley@example.com", TTL: time.Minute, MaxRuns: 1,
	})
	ageGrant(t, store, run.ID)

	if _, err := store.Start(ctx, run.ID, "riley@example.com", false); err != ErrNotFound {
		t.Fatalf("start on an expired grant = %v, want refusal", err)
	}
	after, _ := store.Get(ctx, run.ID)
	if after.Runnable(time.Now()) {
		t.Fatal("an elapsed grant must not report runnable")
	}
}

// TestDecisionsAreTerminalIntegration: approval and rejection each happen once.
func TestDecisionsAreTerminalIntegration(t *testing.T) {
	store := openTestStore(t)
	ctx := context.Background()

	t.Run("no double approval", func(t *testing.T) {
		run, _ := store.Propose(ctx, testProposal("session-e", "noop"))
		if _, err := store.Approve(ctx, run.ID, ApprovalTerms{ApproverID: "a@example.com", ApproverEmail: "a@example.com", TTL: time.Hour, MaxRuns: 1}); err != nil {
			t.Fatalf("first approve: %v", err)
		}
		// A second approver must not be able to re-approve — or widen — a decided run.
		if _, err := store.Approve(ctx, run.ID, ApprovalTerms{ApproverID: "b@example.com", ApproverEmail: "b@example.com", TTL: MaxGrantTTL, MaxRuns: MaxMaxRuns}); err != ErrNotFound {
			t.Fatalf("second approve = %v, want refusal", err)
		}
		after, _ := store.Get(ctx, run.ID)
		if after.MaxRuns != 1 || after.ApproverEmail != "a@example.com" {
			t.Fatalf("the first decision must stand, got %+v", after)
		}
	})

	t.Run("rejected stays rejected", func(t *testing.T) {
		run, _ := store.Propose(ctx, testProposal("session-f", "noop"))
		if _, err := store.Reject(ctx, run.ID, moduleapi.Person{ID: "riley@example.com", Email: "riley@example.com"}, "too broad a WHERE clause"); err != nil {
			t.Fatalf("reject: %v", err)
		}
		if _, err := store.Approve(ctx, run.ID, ApprovalTerms{ApproverID: "riley@example.com", ApproverEmail: "riley@example.com", TTL: time.Hour, MaxRuns: 1}); err != ErrNotFound {
			t.Fatalf("approving a rejected run = %v, want refusal — rejection is terminal", err)
		}
		if _, err := store.Start(ctx, run.ID, "session-f", false); err != ErrNotFound {
			t.Fatal("a rejected run must never be startable")
		}
		after, _ := store.Get(ctx, run.ID)
		if after.RejectReason != "too broad a WHERE clause" {
			t.Fatalf("the reason must be recorded for delivery back to the session, got %q", after.RejectReason)
		}
	})
}

// TestApprovalNarrowingIntegration: an approver may narrow the capability set,
// and the narrowed set is what the claim will resolve credentials for.
func TestApprovalNarrowingIntegration(t *testing.T) {
	store := openTestStore(t)
	ctx := context.Background()
	run, _ := store.Propose(ctx, testProposal("session-g", "noop", "k8s:rollout"))
	narrowed, _ := testRegistry().ParseCapabilities([]string{"noop"})

	approved, err := store.Approve(ctx, run.ID, ApprovalTerms{
		ApproverID: "riley@example.com", ApproverEmail: "riley@example.com", TTL: time.Hour, MaxRuns: 1, Capabilities: narrowed,
	})
	if err != nil {
		t.Fatalf("approve: %v", err)
	}
	if len(approved.Capabilities) != 1 || approved.Capabilities[0] != "noop" {
		t.Fatalf("granted capabilities = %v, want just the narrowed one", approved.Capabilities)
	}
	// Narrowing must NOT change the hash: the same bytes were reviewed.
	if approved.SHA256 != runspec.Hash(testScript, nil) {
		t.Fatal("narrowing capabilities must not change the content address")
	}
}

// TestGrantCeilingsIntegration: the store clamps the caller's terms into the ceilings and above zero.
func TestGrantCeilingsIntegration(t *testing.T) {
	store := openTestStore(t)
	ctx := context.Background()
	run, _ := store.Propose(ctx, testProposal("session-h", "noop"))

	approved, err := store.Approve(ctx, run.ID, ApprovalTerms{
		ApproverID: "riley@example.com", ApproverEmail: "riley@example.com",
		TTL:     100 * time.Hour,
		MaxRuns: 500,
	})
	if err != nil {
		t.Fatalf("approve: %v", err)
	}
	if approved.MaxRuns != MaxMaxRuns {
		t.Fatalf("maxRuns = %d, want it clamped to %d", approved.MaxRuns, MaxMaxRuns)
	}
	if approved.GrantExpiresAt == nil || approved.GrantExpiresAt.After(time.Now().Add(MaxGrantTTL+time.Minute)) {
		t.Fatalf("TTL was not clamped to %s: %v", MaxGrantTTL, approved.GrantExpiresAt)
	}

	// A non-positive TTL clamps up to the default rather than minting a grant dead on arrival.
	dead, _ := store.Propose(ctx, testProposal("session-d2", "noop"))
	approved, err = store.Approve(ctx, dead.ID, ApprovalTerms{ApproverID: "l@example.com", ApproverEmail: "l@example.com", TTL: -time.Hour})
	if err != nil || !approved.Runnable(time.Now()) {
		t.Fatalf("a non-positive TTL must clamp to the default, got %+v, %v", approved, err)
	}
}

// TestSweepsIntegration covers the janitor: lapsed proposals and grants are
// retired, and an execution whose runner never reported is failed rather than
// left hanging (which would also wedge the one-at-a-time guard).
func TestSweepsIntegration(t *testing.T) {
	store := openTestStore(t)
	ctx := context.Background()

	// A grant whose window has closed.
	lapsed := mustApproveRun(t, store, testProposal("session-i", "noop"), ApprovalTerms{TTL: time.Minute})
	ageGrant(t, store, lapsed.ID)
	// A fresh proposal that must survive the sweep.
	fresh, _ := store.Propose(ctx, testProposal("session-j", "noop"))

	swept, err := store.ExpireStale(ctx)
	if err != nil {
		t.Fatalf("ExpireStale: %v", err)
	}
	var sawLapsed bool
	for _, r := range swept {
		if r.ID == lapsed.ID {
			sawLapsed = true
		}
		if r.ID == fresh.ID {
			t.Fatal("a fresh proposal must not be expired")
		}
	}
	if !sawLapsed {
		t.Fatal("an expired grant must be swept")
	}
	after, _ := store.Get(ctx, lapsed.ID)
	if after.Status != runspec.StatusExpired {
		t.Fatalf("status = %q, want expired", after.Status)
	}

	// A run stuck in 'running' past its timeout.
	stuck := mustStartRun(t, store, Proposal{
		VesselName: "session-k", Intent: "stuck", BlastRadius: "none",
		Script: testScript, Capabilities: mustRefs("noop"), TimeoutSeconds: 1,
	}, 1, false)
	if _, err := store.Claim(ctx, stuck.ID, "session-k", nil); err != nil {
		t.Fatalf("claim stuck: %v", err)
	}
	// Negative grace makes "timeout + grace" already in the past.
	failed, err := store.FailStuck(ctx, -10*time.Second, heartbeatGrace, claimWindow)
	if err != nil {
		t.Fatalf("FailStuck: %v", err)
	}
	if len(failed) != 1 || failed[0].ID != stuck.ID {
		t.Fatalf("FailStuck returned %d runs, want the stuck one", len(failed))
	}
}

// shiftRunClock moves a run's started_at and claimed_at into the past, so a
// test can stand where the sweeper stands minutes after the fact.
func shiftRunClock(t *testing.T, store *Store, id int64, startedAgo, claimedAgo time.Duration) {
	t.Helper()
	_, err := store.pool.Exec(context.Background(),
		`UPDATE write_runs.agent_runs
		 SET started_at = now() - make_interval(secs => $2),
		     claimed_at = CASE WHEN claimed_at IS NULL THEN NULL ELSE now() - make_interval(secs => $3) END
		 WHERE id = $1`,
		id, startedAgo.Seconds(), claimedAgo.Seconds())
	if err != nil {
		t.Fatalf("shift run clock: %v", err)
	}
}

const heartbeatGrace = runspec.HeartbeatGraceSeconds * time.Second

// TestFailStuckFollowsHeartbeatIntegration: a heartbeating run outlives its
// timeout, and fails only once the heartbeats stop.
func TestFailStuckFollowsHeartbeatIntegration(t *testing.T) {
	store := openTestStore(t)
	ctx := context.Background()

	p := testProposal("session-long", "noop")
	p.TimeoutSeconds = 900
	run := mustStartRun(t, store, p, 2, false)
	if _, err := store.Claim(ctx, run.ID, "session-long", nil); err != nil {
		t.Fatalf("claim: %v", err)
	}
	beatAgo := func(ago time.Duration) {
		t.Helper()
		if err := store.Heartbeat(ctx, run.ID, nil); err != nil {
			t.Fatalf("heartbeat: %v", err)
		}
		if _, err := store.pool.Exec(ctx,
			`UPDATE write_runs.agent_runs SET heartbeat_at = now() - make_interval(secs => $2) WHERE id = $1`,
			run.ID, ago.Seconds()); err != nil {
			t.Fatalf("shift heartbeat: %v", err)
		}
	}
	swept := func() bool {
		t.Helper()
		failed, err := store.FailStuck(ctx, stuckGrace, heartbeatGrace, claimWindow)
		if err != nil {
			t.Fatalf("FailStuck: %v", err)
		}
		for _, r := range failed {
			if r.ID == run.ID {
				return true
			}
		}
		return false
	}

	shiftRunClock(t, store, run.ID, 3*time.Hour, 3*time.Hour)
	beatAgo(30 * time.Second)
	if swept() {
		t.Fatal("a run three hours past its timeout was failed while still heartbeating")
	}
	beatAgo(heartbeatGrace + time.Second)
	if !swept() {
		t.Fatal("a run whose heartbeats stopped must be failed")
	}
	if err := store.Heartbeat(ctx, run.ID, nil); !errors.Is(err, ErrNotFound) {
		t.Fatalf("heartbeat on a failed run = %v, want ErrNotFound", err)
	}

	// A re-run starts with no heartbeat, so a stale one cannot fail it.
	rerun, err := store.Start(ctx, run.ID, "session-long", false)
	if err != nil {
		t.Fatalf("re-start: %v", err)
	}
	if rerun.HeartbeatAt != nil {
		t.Fatalf("re-run kept heartbeat %v, want it cleared", rerun.HeartbeatAt)
	}
}

// TestFailStuckMeasuresFromClaimIntegration: a run started against a sleeping
// pod is claimed minutes later, and its timeout must count from that claim.
// Shape of the incident: started, claimed ~11 min later with a 900s deadline,
// then swept ~6.3 min into the script.
func TestFailStuckMeasuresFromClaimIntegration(t *testing.T) {
	store := openTestStore(t)
	ctx := context.Background()

	start := func(vessel string) *Run {
		t.Helper()
		p := testProposal(vessel, "noop")
		p.TimeoutSeconds = 900
		return mustStartRun(t, store, p, 1, false)
	}
	sweptIDs := func() map[int64]*Run {
		t.Helper()
		failed, err := store.FailStuck(ctx, stuckGrace, heartbeatGrace, claimWindow)
		if err != nil {
			t.Fatalf("FailStuck: %v", err)
		}
		out := map[int64]*Run{}
		for _, r := range failed {
			out[r.ID] = r
		}
		return out
	}

	late := start("session-late")
	if _, err := store.Claim(ctx, late.ID, "session-late", nil); err != nil {
		t.Fatalf("claim: %v", err)
	}
	shiftRunClock(t, store, late.ID, 17*time.Minute+16*time.Second, 6*time.Minute+20*time.Second)
	if _, swept := sweptIDs()[late.ID]; swept {
		t.Fatal("a run 6 minutes into a 15-minute deadline was failed because its pod woke late")
	}
	if got, _ := store.Get(ctx, late.ID); got.Status != runspec.StatusRunning {
		t.Fatalf("status = %q, want running", got.Status)
	}

	// Past its own deadline plus grace, counted from the claim, it is stuck.
	shiftRunClock(t, store, late.ID, 30*time.Minute, 15*time.Minute+stuckGrace+time.Second)
	if _, swept := sweptIDs()[late.ID]; !swept {
		t.Fatal("a claimed run past timeout + grace must be failed")
	}

	// Unclaimed and still inside the claim window: the pod is waking.
	waking := start("session-waking")
	shiftRunClock(t, store, waking.ID, 11*time.Minute, 0)
	if _, swept := sweptIDs()[waking.ID]; swept {
		t.Fatal("an unclaimed run inside the claim window must not be failed")
	}

	// Unclaimed past the window: no runner is coming, and the guard is released.
	shiftRunClock(t, store, waking.ID, claimWindow+time.Second, 0)
	swept, ok := sweptIDs()[waking.ID]
	if !ok {
		t.Fatal("an unclaimed run past the claim window must be failed")
	}
	if swept.ClaimedAt != nil {
		t.Fatal("the swept row must say it was never claimed")
	}
	if _, err := store.Claim(ctx, waking.ID, "session-waking", nil); err != ErrNotFound {
		t.Fatalf("claiming a run the sweeper failed got %v, want ErrNotFound", err)
	}
}

// TestClaimIsPerVesselIntegration: the claim must never hand one vessel's
// runner another vessel's work — on either the next-up or the targeted form.
func TestClaimIsPerVesselIntegration(t *testing.T) {
	store := openTestStore(t)
	ctx := context.Background()

	mine := mustStartRun(t, store, testProposal("session-mine", "noop"), 1, false)

	if _, err := store.ClaimNext(ctx, "session-other"); err != ErrNotFound {
		t.Fatalf("another vessel's runner got %v, want ErrNotFound", err)
	}
	if _, err := store.Claim(ctx, mine.ID, "session-other", nil); err != ErrNotFound {
		t.Fatalf("another vessel's targeted claim got %v, want ErrNotFound", err)
	}
	got, err := store.ClaimNext(ctx, "session-mine")
	if err != nil {
		t.Fatalf("ClaimNext for the owner: %v", err)
	}
	if got.ID != mine.ID {
		t.Fatalf("claimed run %d, want %d", got.ID, mine.ID)
	}
	if got.ClaimedAt == nil {
		t.Fatal("a successful claim must stamp ClaimedAt")
	}
}

// TestClaimIsConsumingIntegration: one started execution is handed out at most
// once — the property that stops a run whose completion report went missing
// from being executed again — and a re-run (a fresh start) is claimable again.
func TestClaimIsConsumingIntegration(t *testing.T) {
	store := openTestStore(t)
	ctx := context.Background()

	run := mustStartRun(t, store, testProposal("session-c", "noop"), 2, false)

	if _, err := store.Claim(ctx, run.ID, "session-c", nil); err != nil {
		t.Fatalf("first claim: %v", err)
	}
	if _, err := store.Claim(ctx, run.ID, "session-c", nil); err != ErrNotFound {
		t.Fatalf("second targeted claim got %v, want ErrNotFound", err)
	}
	if _, err := store.ClaimNext(ctx, "session-c"); err != ErrNotFound {
		t.Fatalf("ClaimNext after the claim was consumed got %v, want ErrNotFound", err)
	}

	// Finish and re-start: the fresh execution must be claimable again.
	if _, err := store.Finish(ctx, run.ID, 0); err != nil {
		t.Fatalf("finish: %v", err)
	}
	restarted, err := store.Start(ctx, run.ID, "session-c", false)
	if err != nil {
		t.Fatalf("re-start: %v", err)
	}
	if restarted.ClaimedAt != nil {
		t.Fatal("a fresh start must reset ClaimedAt")
	}
	if _, err := store.Claim(ctx, run.ID, "session-c", nil); err != nil {
		t.Fatalf("claiming the re-run: %v", err)
	}
}

// TestLogStreamingIntegration: concurrent chunks all land, in order, without
// colliding on the per-run sequence.
func TestLogStreamingIntegration(t *testing.T) {
	store := openTestStore(t)
	ctx := context.Background()
	run := mustStartRun(t, store, testProposal("session-l", "noop"), 1, false)

	const chunks = 20
	var wg sync.WaitGroup
	wg.Add(chunks)
	for i := range chunks {
		go func(i int) {
			defer wg.Done()
			if err := store.AppendLog(ctx, run.ID, "stdout", "line\n"); err != nil {
				t.Errorf("append %d: %v", i, err)
			}
		}(i)
	}
	wg.Wait()

	text, err := store.Log(ctx, run.ID, 0)
	if err != nil {
		t.Fatalf("log: %v", err)
	}
	if want := chunks * len("line\n"); len(text) != want {
		t.Fatalf("log is %d bytes, want %d — a chunk was lost to a seq collision", len(text), want)
	}
	events, _ := store.Events(ctx, run.ID, 0)
	for i := 1; i < len(events); i++ {
		if events[i].Seq <= events[i-1].Seq {
			t.Fatalf("events out of order at %d: %d then %d", i, events[i-1].Seq, events[i].Seq)
		}
	}
}

// TestPendingForVesselsIntegration backs the dashboard's "needs you" overlay in
// one query rather than one per card.
func TestPendingForVesselsIntegration(t *testing.T) {
	store := openTestStore(t)
	ctx := context.Background()

	pending, _ := store.Propose(ctx, testProposal("session-m", "noop"))
	decided, _ := store.Propose(ctx, testProposal("session-n", "noop"))
	if _, err := store.Reject(ctx, decided.ID, moduleapi.Person{ID: "l@example.com", Email: "l@example.com"}, "no"); err != nil {
		t.Fatalf("reject: %v", err)
	}

	got, err := store.PendingForVessels(ctx, []string{"session-m", "session-n", "session-absent"})
	if err != nil {
		t.Fatalf("PendingForVessels: %v", err)
	}
	if len(got["session-m"]) != 1 || got["session-m"][0].ID != pending.ID {
		t.Fatalf("session-m should have one pending proposal, got %+v", got["session-m"])
	}
	if len(got["session-n"]) != 0 {
		t.Fatal("a decided proposal must not keep flagging for a human")
	}
}

func mustRefs(caps ...string) []Ref {
	refs, err := testRegistry().ParseCapabilities(caps)
	if err != nil {
		panic(err)
	}
	return refs
}

func TestAccessGrantsStorageAndClaimGatingIntegration(t *testing.T) {
	store := openTestStore(t)
	ctx := context.Background()

	// Grant-free proposal writes an empty JSON array and is claimable.
	plain := mustStartRun(t, store, testProposal("session-plain", "noop"), 1, false)
	if got, err := store.ClaimNext(ctx, "session-plain"); err != nil || got.ID != plain.ID {
		t.Fatalf("claim of grant-free run = %v, %v; want id %d", got, err, plain.ID)
	}

	// Grant-carrying proposal preserves exact canonical spec bytes verbatim.
	spec, err := runspec.CanonicalJSON(json.RawMessage(`{"table":"a<b&c>d","n":1e30,"actions":["x"]}`))
	if err != nil {
		t.Fatalf("canonical: %v", err)
	}
	grantProp := testProposal("session-grants", "noop")
	grantProp.AccessGrants = []runspec.AccessGrant{{Kind: "demo:table", Spec: spec, Meta: json.RawMessage(`{"rows":12}`)}}
	grun, err := store.Propose(ctx, grantProp)
	if err != nil {
		t.Fatalf("propose grants: %v", err)
	}
	wantHash, err := runspec.ApprovalHash(testScript, nil, grantProp.AccessGrants)
	if err != nil {
		t.Fatalf("approval hash: %v", err)
	}
	if grun.SHA256 != wantHash {
		t.Fatalf("sha256 = %q, want %q", grun.SHA256, wantHash)
	}
	if string(grun.AccessGrants[0].Spec) != string(spec) {
		t.Fatalf("stored spec = %s, want exact canonical bytes %s", grun.AccessGrants[0].Spec, spec)
	}

	if _, err := store.Approve(ctx, grun.ID, ApprovalTerms{ApproverID: "l@example.com", ApproverEmail: "l@example.com", TTL: time.Hour, MaxRuns: 1}); err != nil {
		t.Fatalf("approve grants: %v", err)
	}
	started, err := store.Start(ctx, grun.ID, "session-grants", false)
	if err != nil {
		t.Fatalf("start grants: %v", err)
	}

	// RefundAttempt guards against racing across restarts (pod_attempt).
	if _, err := store.RefundAttempt(ctx, grun.ID, nil, started.PodAttempt, 125); err != nil {
		t.Fatalf("RefundAttempt(1): %v", err)
	}
	afterRefund, err := store.Get(ctx, grun.ID)
	if err != nil || afterRefund.Status != runspec.StatusFailed || afterRefund.RunsUsed != 0 {
		t.Fatalf("after refund = %+v, %v; want failed with 0 runs used", afterRefund, err)
	}
	restarted, err := store.Start(ctx, grun.ID, "session-grants", false)
	if err != nil || restarted.PodAttempt != started.PodAttempt+1 {
		t.Fatalf("restart = %+v, %v", restarted, err)
	}
	if _, err := store.RefundAttempt(ctx, grun.ID, nil, started.PodAttempt, 125); !errors.Is(err, ErrNotFound) {
		t.Fatalf("stale RefundAttempt = %v, want ErrNotFound", err)
	}
	claimed, err := store.ClaimNext(ctx, "session-grants")
	if err != nil || claimed.ID != grun.ID || string(claimed.AccessGrants[0].Spec) != string(spec) {
		t.Fatalf("ClaimNext = %+v, %v", claimed, err)
	}

	// Corrupt stored access_grants fail closed.
	if _, err := store.pool.Exec(ctx, `UPDATE write_runs.agent_runs SET access_grants = '{}'::json WHERE id = $1`, grun.ID); err != nil {
		t.Fatalf("corrupt access_grants: %v", err)
	}
	broken, err := store.Get(ctx, grun.ID)
	if err != nil {
		t.Fatalf("get broken: %v", err)
	}
	if broken.AccessGrantsErr == nil {
		t.Fatal("corrupt access_grants must set AccessGrantsErr")
	}
}

// TestBudgetCheckRefusesOverspendIntegration: whatever path writes the row, the
// database refuses a grant spent past its budget (agent_runs_budget_check).
func TestBudgetCheckRefusesOverspendIntegration(t *testing.T) {
	store := openTestStore(t)
	ctx := context.Background()
	run := mustApproveRun(t, store, testProposal("session-cap", "noop"), ApprovalTerms{ApproverID: "riley@example.com", ApproverEmail: "riley@example.com"})
	_, err := store.pool.Exec(ctx, "UPDATE write_runs.agent_runs SET runs_used = max_runs + 1 WHERE id = $1", run.ID)
	if err == nil || !strings.Contains(err.Error(), "agent_runs_budget_check") {
		t.Fatalf("overspending the grant = %v, want agent_runs_budget_check to refuse it", err)
	}
}

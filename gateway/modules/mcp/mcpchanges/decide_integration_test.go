package mcpchanges

// Runs against a real Postgres, and skips itself unless POSEIDON_TEST_DATABASE_URL is set.

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi/moduletest"
)

// schemaOnly migrates the module's schema; the module package imports this one.
type schemaOnly struct{}

func (schemaOnly) Manifest() moduleapi.Manifest {
	return moduleapi.Manifest{ID: "mcp", Title: "MCP", Owners: []string{"@octocat"}, Migrations: os.DirFS(filepath.Join("..", "migrations"))}
}

func (schemaOnly) Provision(context.Context, moduleapi.Host) error { return nil }

func openTestStore(t *testing.T) *Store {
	t.Helper()
	pool := moduletest.Database(t, schemaOnly{})
	_, _ = pool.Exec(context.Background(), "DELETE FROM mcp.mcp_change_sets")
	return New(pool)
}

type wakes struct {
	mu      sync.Mutex
	prompts []string
	keys    []string
}

func (w *wakes) Inject(_ context.Context, to moduleapi.ChatRef, relay, prompt string, _ moduleapi.Shown) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.prompts = append(w.prompts, to.Vessel+"|"+relay+"|"+prompt)
	w.keys = append(w.keys, to.SessionKey)
	return nil
}

func (w *wakes) all() []string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return append([]string(nil), w.prompts...)
}

// fakeUpstream answers each call by tool name: "fail_*" is a tool error, anything else succeeds.
type fakeUpstream struct {
	mu    sync.Mutex
	sent  []string
	opens atomic.Int32
	delay time.Duration
}

func (f *fakeUpstream) Open(context.Context, *Set) (Sender, error) {
	f.opens.Add(1)
	return f, nil
}

func (f *fakeUpstream) Call(_ context.Context, tool string, args json.RawMessage) (json.RawMessage, error) {
	time.Sleep(f.delay)
	f.mu.Lock()
	f.sent = append(f.sent, tool+" "+string(args))
	f.mu.Unlock()
	if strings.HasPrefix(tool, "fail_") {
		return json.RawMessage(`{"content":[{"type":"text","text":"permission denied"}],"isError":true}`), nil
	}
	return json.RawMessage(`{"content":[{"type":"text","text":"done: ` + tool + `"}]}`), nil
}

func (f *fakeUpstream) Close(context.Context) {}

func (f *fakeUpstream) calls() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.sent...)
}

func hold(t *testing.T, s *Store, vessel, key, tool, args string) (*Set, int) {
	t.Helper()
	set, seq, _, err := s.Hold(context.Background(), Hold{VesselName: vessel, SessionKey: key, OwnerID: "riley@example.com",
		ServerID: "gslides", ServerTitle: "Google Slides", MCPURL: "https://slides.example/mcp", Tool: tool, Arguments: args})
	if err != nil {
		t.Fatalf("Hold(%s): %v", tool, err)
	}
	return set, seq
}

func TestHoldJoinsTheChatsPendingSet(t *testing.T) {
	s := openTestStore(t)
	a, seqA := hold(t, s, "session-a", "chat-1", "update_presentation", `{"id":"p1", "title": "Q3"}`)
	b, seqB := hold(t, s, "session-a", "chat-1", "create_slide", `{"id":"p1"}`)
	other, _ := hold(t, s, "session-a", "chat-2", "create_slide", `{"id":"p2"}`)
	if a.ID != b.ID || seqA != 1 || seqB != 2 || b.CallCount != 2 || other.ID == a.ID {
		t.Fatalf("sets = %d/%d (seq %d,%d), other chat %d; want one set per chat, calls in order", a.ID, b.ID, seqA, seqB, other.ID)
	}
	got, err := s.Get(context.Background(), a.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Calls[0].Arguments != `{"id":"p1", "title": "Q3"}` || got.OwnerID != "riley@example.com" || got.State != StatePending {
		t.Errorf("stored = %+v; want arguments verbatim and the owner", got)
	}
	if got.SHA256 != Hash("gslides", got.Calls) || got.SHA256 == a.SHA256 {
		t.Errorf("hash = %s; want it over every call, changing as calls join", got.SHA256)
	}
	if off := time.Until(got.ExpiresAt) - PendingTTL; off.Abs() > time.Hour {
		t.Errorf("expires_at = %s; want %s out", got.ExpiresAt, PendingTTL)
	}
}

func TestApproveExecutesInOrderAndWakesTheChat(t *testing.T) {
	s := openTestStore(t)
	up, w := &fakeUpstream{}, &wakes{}
	d := &Decider{Store: s, Exec: up, Notify: w}
	hold(t, s, "session-b", "chat-1", "update_presentation", `{"id":"p1"}`)
	set, _ := hold(t, s, "session-b", "chat-1", "create_slide", `{"after":3}`)
	if _, err := s.SetSummary(context.Background(), set.ID, "session-b", "chat-1", "Retitle the Q3 deck and add a slide"); err != nil {
		t.Fatal(err)
	}

	done, derr := d.Approve(context.Background(), set.ID, "riley@example.com", set.SHA256)
	if derr != nil {
		t.Fatal(derr)
	}
	if done.State != StateExecuted || len(done.Calls) != 2 || done.Calls[1].Result == nil {
		t.Fatalf("approved = %+v; want executed with both results", done)
	}
	if got := up.calls(); len(got) != 2 || got[0] != `update_presentation {"id":"p1"}` || got[1] != `create_slide {"after":3}` {
		t.Errorf("sent = %v; want the stored calls in order, arguments verbatim", got)
	}
	p := w.all()
	if len(p) != 1 || !strings.HasPrefix(p[0], "session-b|mcp-change|") || w.keys[0] != "chat-1" ||
		!strings.Contains(p[0], "applied") || !strings.Contains(p[0], "done: create_slide") {
		t.Errorf("wake = %v (keys %v); want the outcome in the originating chat", p, w.keys)
	}
	stored, _ := s.Get(context.Background(), set.ID)
	if stored.State != StateExecuted || stored.DecidedBy != "riley@example.com" || stored.Calls[0].ExecutedAt == nil {
		t.Errorf("stored = %+v", stored)
	}
}

func TestApproveStopsAtTheFirstFailure(t *testing.T) {
	s := openTestStore(t)
	up, w := &fakeUpstream{}, &wakes{}
	d := &Decider{Store: s, Exec: up, Notify: w}
	hold(t, s, "session-c", "", "update_presentation", `{}`)
	hold(t, s, "session-c", "", "fail_delete", `{}`)
	set, _ := hold(t, s, "session-c", "", "create_slide", `{}`)
	done, derr := d.Approve(context.Background(), set.ID, "riley@example.com", set.SHA256)
	if derr != nil {
		t.Fatal(derr)
	}
	if done.State != StateFailed || len(up.calls()) != 2 || done.Calls[2].Result != nil || !done.Calls[1].IsError {
		t.Errorf("approved = %+v, sent %v; want failed after call 2 with call 3 never sent", done, up.calls())
	}
	if p := w.all(); len(p) != 1 || !strings.Contains(p[0], "FAILED") || !strings.Contains(p[0], "permission denied") ||
		!strings.Contains(p[0], "Call 3 of 3 `create_slide`: not sent") {
		t.Errorf("wake = %v", p)
	}
}

func TestApproveGuards(t *testing.T) {
	s := openTestStore(t)
	up, w := &fakeUpstream{}, &wakes{}
	d := &Decider{Store: s, Exec: up, Notify: w}
	set, _ := hold(t, s, "session-d", "", "update_presentation", `{}`)
	ctx := context.Background()

	if _, derr := d.Approve(ctx, set.ID, "jordan@example.com", set.SHA256); derr == nil || derr.Status != http.StatusForbidden {
		t.Errorf("non-owner approve = %v; want 403", derr)
	}
	if _, derr := d.Reject(ctx, set.ID, "jordan@example.com", "no"); derr == nil || derr.Status != http.StatusForbidden {
		t.Errorf("non-owner reject = %v; want 403", derr)
	}
	stale := set.SHA256
	hold(t, s, "session-d", "", "create_slide", `{}`)
	if _, derr := d.Approve(ctx, set.ID, "riley@example.com", stale); derr == nil || derr.Code != "hash_mismatch" {
		t.Errorf("approve with the hash from before a call joined = %v; want hash_mismatch", derr)
	}
	if _, derr := d.Approve(ctx, set.ID, "riley@example.com", ""); derr == nil || derr.Code != "hash_mismatch" {
		t.Errorf("approve with no hash = %v; want hash_mismatch", derr)
	}
	if len(up.calls()) != 0 || len(w.all()) != 0 {
		t.Errorf("a refused decision sent %v or woke %v", up.calls(), w.all())
	}
}

func TestApproveIsAtMostOnce(t *testing.T) {
	s := openTestStore(t)
	up, w := &fakeUpstream{delay: 50 * time.Millisecond}, &wakes{}
	d := &Decider{Store: s, Exec: up, Notify: w}
	set, _ := hold(t, s, "session-e", "", "update_presentation", `{}`)
	var wg sync.WaitGroup
	var ok, refused atomic.Int32
	for range 5 {
		wg.Go(func() {
			if _, derr := d.Approve(context.Background(), set.ID, "riley@example.com", set.SHA256); derr == nil {
				ok.Add(1)
			} else if derr.Status == http.StatusConflict {
				refused.Add(1)
			}
		})
	}
	wg.Wait()
	if ok.Load() != 1 || refused.Load() != 4 || len(up.calls()) != 1 || up.opens.Load() != 1 {
		t.Errorf("ok=%d refused=%d sent=%v opens=%d; want exactly one execution", ok.Load(), refused.Load(), up.calls(), up.opens.Load())
	}
	if _, derr := d.Approve(context.Background(), set.ID, "riley@example.com", set.SHA256); derr == nil {
		t.Error("an executed set was approved again")
	}
}

func TestARejectionWakesAndAnExpiryOnlyNotes(t *testing.T) {
	s := openTestStore(t)
	up, w, n := &fakeUpstream{}, &wakes{}, &notes{}
	var discarded []int64
	d := &Decider{Store: s, Exec: up, Notify: w, Record: n,
		Discard: func(_ context.Context, set *Set) { discarded = append(discarded, set.ID) }}
	ctx := context.Background()

	set, _ := hold(t, s, "session-f", "chat-9", "create_draft", `{"to":"bob"}`)
	rejected, derr := d.Reject(ctx, set.ID, "riley@example.com", "wrong recipient")
	if derr != nil || rejected.State != StateRejected || rejected.RejectReason != "wrong recipient" {
		t.Fatalf("reject = %+v, %v", rejected, derr)
	}
	if _, derr := d.Approve(ctx, set.ID, "riley@example.com", set.SHA256); derr == nil {
		t.Error("a rejected set was approved")
	}

	old, _ := hold(t, s, "session-g", "", "create_draft", `{}`)
	if _, err := s.pool.Exec(ctx, "UPDATE mcp.mcp_change_sets SET expires_at = now() - interval '1 minute' WHERE id = $1", old.ID); err != nil {
		t.Fatal(err)
	}
	if _, derr := d.Approve(ctx, old.ID, "riley@example.com", old.SHA256); derr == nil || derr.Code != "expired" {
		t.Errorf("approve after expiry = %v; want expired", derr)
	}
	d.Sweep(ctx)
	if got, _ := s.Get(ctx, old.ID); got.State != StateExpired {
		t.Errorf("swept state = %s; want expired", got.State)
	}
	fresh, _ := hold(t, s, "session-g", "", "create_draft", `{}`)
	if fresh.ID == old.ID {
		t.Error("a call after expiry joined the expired set")
	}

	p := w.all()
	if len(up.calls()) != 0 || len(p) != 1 || !strings.Contains(p[0], "rejected") || !strings.Contains(p[0], "wrong recipient") ||
		w.keys[0] != "chat-9" {
		t.Errorf("sent %v, wakes %v; want a rejection prompt, none for the expiry, and nothing sent", up.calls(), p)
	}
	if last := n.sets[len(n.sets)-1]; last.ID != old.ID || last.State != StateExpired {
		t.Errorf("the chat's last note = %+v; want the expiry", last)
	}
	if len(discarded) != 2 || discarded[0] != set.ID || discarded[1] != old.ID {
		t.Errorf("discarded %v; want the rejected and the expired set", discarded)
	}
}

// A set left approved by a restart mid-send is failed, never re-sent.
func TestSweepFailsInterruptedExecution(t *testing.T) {
	s := openTestStore(t)
	w := &wakes{}
	var discarded []int64
	d := &Decider{Store: s, Exec: &fakeUpstream{}, Notify: w, Discard: func(_ context.Context, set *Set) { discarded = append(discarded, set.ID) }}
	ctx := context.Background()
	set, _ := hold(t, s, "session-h", "", "update_presentation", `{}`)
	if _, err := s.Claim(ctx, set.ID, "riley@example.com", set.SHA256); err != nil {
		t.Fatal(err)
	}
	if _, err := s.pool.Exec(ctx, "UPDATE mcp.mcp_change_sets SET decided_at = now() - interval '1 hour' WHERE id = $1", set.ID); err != nil {
		t.Fatal(err)
	}
	d.Sweep(ctx)
	got, _ := s.Get(ctx, set.ID)
	if got.State != StateFailed {
		t.Errorf("state = %s; want failed", got.State)
	}
	if p := w.all(); len(p) != 1 || !strings.Contains(p[0], "never re-sent") {
		t.Errorf("wake = %v", p)
	}
	if len(discarded) != 1 || discarded[0] != set.ID {
		t.Errorf("discarded %v; want the interrupted set", discarded)
	}
}

type notes struct{ sets []*Set }

func (n *notes) RecordDecision(_ context.Context, set *Set) { n.sets = append(n.sets, set) }

func TestOnlyTheHoldingVesselSummarisesOrWithdraws(t *testing.T) {
	s := openTestStore(t)
	ctx := context.Background()
	set, _ := hold(t, s, "session-i", "", "update_presentation", `{}`)
	for vessel, chat := range map[string]string{"session-other": "", "session-i": "chat-other"} {
		if _, err := s.SetSummary(ctx, set.ID, vessel, chat, "x"); !errors.Is(err, ErrNotFound) {
			t.Errorf("summary from %s/%s = %v; want ErrNotFound", vessel, chat, err)
		}
	}

	up, w, n := &fakeUpstream{}, &wakes{}, &notes{}
	var discarded []int64
	d := &Decider{Store: s, Exec: up, Notify: w, Record: n, Discard: func(_ context.Context, set *Set) { discarded = append(discarded, set.ID) }}
	gone, _ := hold(t, s, "session-j", "", "create_draft", `{"to":"bob"}`)
	for vessel, chat := range map[string]string{"session-other": "", "session-j": "chat-other"} {
		if _, err := d.Withdraw(ctx, gone.ID, vessel, chat, ""); !errors.Is(err, ErrNotFound) {
			t.Errorf("withdrawal from %s/%s = %v; want ErrNotFound", vessel, chat, err)
		}
	}
	got, err := d.Withdraw(ctx, gone.ID, "session-j", "", "wrong recipient")
	if err != nil || got.State != StateWithdrawn || got.RejectReason != "wrong recipient" {
		t.Fatalf("withdraw = %+v, %v", got, err)
	}
	if _, derr := d.Approve(ctx, gone.ID, "riley@example.com", gone.SHA256); derr == nil {
		t.Error("a withdrawn set was approved")
	}
	if fresh, _ := hold(t, s, "session-j", "", "create_draft", `{"to":"ann"}`); fresh.ID == gone.ID {
		t.Error("a call after withdrawal joined the withdrawn set")
	}
	if len(up.calls()) != 0 || len(w.all()) != 0 || len(n.sets) != 1 || len(discarded) != 1 || discarded[0] != gone.ID {
		t.Errorf("sent %v, wakes %v, notes %d, discarded %v; want one note, one discard, nothing sent or woken",
			up.calls(), w.all(), len(n.sets), discarded)
	}
	pending, err := s.PendingForVessels(context.Background(), []string{"session-i"})
	if err != nil || len(pending["session-i"]) != 1 || pending["session-i"][0].CallCount != 1 {
		t.Errorf("PendingForVessels = %v, %v", pending, err)
	}
	mine, err := s.PendingForOwner(context.Background(), "riley@example.com")
	if err != nil || len(mine) == 0 {
		t.Errorf("PendingForOwner = %v, %v", mine, err)
	}
}

func TestAProposalIsItsOwnSetInTheProposersChat(t *testing.T) {
	ctx := context.Background()
	s := openTestStore(t)
	own, _ := hold(t, s, "session-p", "chat-1", "create_slide", `{}`)
	proposal, _, _, err := s.Hold(ctx, Hold{VesselName: "session-p", SessionKey: "chat-1", OwnerID: "jordan@example.com",
		ProposedBy: "casey@example.com", ServerID: "gslides", ServerTitle: "Google Slides", MCPURL: "https://slides.example/mcp",
		Tool: "create_slide", Arguments: `{"for":"jordan"}`})
	if err != nil {
		t.Fatal(err)
	}
	again, _ := hold(t, s, "session-p", "chat-1", "update_presentation", `{}`)
	if proposal.ID == own.ID || again.ID != own.ID || again.CallCount != 2 {
		t.Fatalf("own %d, proposal %d, own again %d (%d calls); want the proposal apart, the own set intact",
			own.ID, proposal.ID, again.ID, again.CallCount)
	}
	got, _ := s.Get(ctx, proposal.ID)
	if got.OwnerID != "jordan@example.com" || got.ProposedBy != "casey@example.com" || got.State != StatePending {
		t.Errorf("proposal = %+v", got)
	}
	mine, _ := s.PendingForOwner(ctx, "jordan@example.com")
	if len(mine) != 1 || mine[0].ProposedBy != "casey@example.com" {
		t.Errorf("Jordan's pending = %+v", mine)
	}
	n, err := s.OtherPendingProposals(ctx, Hold{VesselName: "session-q", SessionKey: "", OwnerID: "jordan@example.com",
		ProposedBy: "casey@example.com", ServerID: "gslides"})
	if err != nil || n != 1 {
		t.Errorf("other pending from another chat = %d, %v; want 1", n, err)
	}
	if n, _ := s.OtherPendingProposals(ctx, Hold{VesselName: "session-p", SessionKey: "chat-1", OwnerID: "jordan@example.com",
		ProposedBy: "casey@example.com", ServerID: "gslides"}); n != 0 {
		t.Errorf("the chat's own proposal counted against it: %d", n)
	}
}

func TestDelegations(t *testing.T) {
	ctx := context.Background()
	s := openTestStore(t)
	if _, err := s.pool.Exec(ctx, "DELETE FROM mcp.mcp_delegations"); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := s.Delegate(ctx, "jordan@example.com", "casey@example.com", "gcal"); err != nil {
			t.Fatal(err)
		}
	}
	if ok, _ := s.Delegated(ctx, "jordan@example.com", "casey@example.com", "gcal"); !ok {
		t.Error("delegation not found")
	}
	if ok, _ := s.Delegated(ctx, "casey@example.com", "jordan@example.com", "gcal"); ok {
		t.Error("a delegation works both ways")
	}
	if ds, _ := s.Delegations(ctx, "jordan@example.com"); len(ds) != 1 || ds[0].Proposer != "casey@example.com" || ds[0].ServerID != "gcal" {
		t.Errorf("delegations = %+v", ds)
	}
	p, _, _, err := s.Hold(ctx, Hold{VesselName: "session-f", OwnerID: "jordan@example.com", ProposedBy: "casey@example.com",
		ServerID: "gcal", MCPURL: "https://cal.example/mcp", Tool: "create_event", Arguments: `{}`})
	if err != nil {
		t.Fatal(err)
	}
	pending, err := s.Undelegate(ctx, "jordan@example.com", "casey@example.com", "gcal")
	if err != nil || len(pending) != 1 || pending[0] != p.ID {
		t.Errorf("undelegate = %v, %v; want the pending proposal back to reject", pending, err)
	}
	if _, err := s.Undelegate(ctx, "jordan@example.com", "casey@example.com", "gcal"); !errors.Is(err, ErrNotFound) {
		t.Errorf("second undelegate = %v", err)
	}
}

func TestAProposalsOutcomeKeepsTheResultsFromTheProposer(t *testing.T) {
	ctx := context.Background()
	s := openTestStore(t)
	up, w := &fakeUpstream{}, &wakes{}
	d := &Decider{Store: s, Exec: up, Notify: w}
	set, _, _, err := s.Hold(ctx, Hold{VesselName: "session-f", SessionKey: "chat-1", OwnerID: "jordan@example.com",
		ProposedBy: "casey@example.com", ServerID: "gcal", ServerTitle: "Google Calendar", MCPURL: "https://cal.example/mcp",
		Tool: "create_event", Arguments: `{"summary":"Yoni"}`})
	if err != nil {
		t.Fatal(err)
	}
	if _, derr := d.Approve(ctx, set.ID, "casey@example.com", set.SHA256); derr == nil || derr.Code != "forbidden" {
		t.Fatalf("the proposer approved their own proposal: %v", derr)
	}
	_, _ = s.pool.Exec(ctx, "DELETE FROM mcp.mcp_delegations")
	if _, derr := d.Approve(ctx, set.ID, "jordan@example.com", set.SHA256); derr == nil || derr.Code != "not_delegated" {
		t.Fatalf("a proposal approved after its delegation was removed: %v", derr)
	}
	if err := s.Delegate(ctx, "jordan@example.com", "casey@example.com", "gcal"); err != nil {
		t.Fatal(err)
	}
	done, derr := d.Approve(ctx, set.ID, "jordan@example.com", set.SHA256)
	if derr != nil || done.State != StateExecuted || done.Calls[0].Result == nil {
		t.Fatalf("approve = %+v, %v", done, derr)
	}
	p := w.all()
	if len(p) != 1 || !strings.Contains(p[0], "`create_event` succeeded.") || strings.Contains(p[0], "done: create_event") {
		t.Errorf("wake = %v; want the status without the owner's result", p)
	}
}

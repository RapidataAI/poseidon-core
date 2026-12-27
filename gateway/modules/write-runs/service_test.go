package writeruns

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/RapidataAI/poseidon-core/gateway/modules/write-runs/runs"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi/moduletest"
	"github.com/RapidataAI/poseidon-core/pkg/runspec"
	"github.com/RapidataAI/poseidon-core/pkg/writerunsapi"
)

// The write-runs.runs service reads runs and decides them for a person under the dashboard's checks and
// its gates, which refuse approvals and every start, and tells subscribers every committed transition.
func TestRunsServiceIntegration(t *testing.T) {
	h := newRunHarness(t, []moduletest.Option{moduletest.WithAuthz(moduletest.Authz{Admins: []string{"admin@example.com"}, AdminOnly: []moduleapi.Permission{runs.PermDecideAny}})},
		vesselWithRunner("session-a", "agent-token"), vesselWithRunner("session-b", "agent-token-b"))
	svc, ok := writerunsapi.UseRuns(fakeServices(h.host.Offered()))
	if !ok {
		t.Fatal("write-runs offers no write-runs.runs")
	}
	got := make(chan writerunsapi.RunTransition, 16)
	svc.OnTransition("audit", func(context.Context, writerunsapi.RunTransition) { panic("a broken subscriber") })
	svc.OnTransition("audit", func(_ context.Context, tr writerunsapi.RunTransition) { got <- tr })
	gate := map[writerunsapi.GatePhase]string{}
	var sawCapabilities, sawTampered bool
	svc.Gate("rewriter", func(_ context.Context, v writerunsapi.RunView, _ moduleapi.Person, _ writerunsapi.GatePhase) error {
		if len(v.Capabilities) > 0 {
			v.Capabilities[0] = "tampered"
		}
		return nil
	})
	svc.Gate("freeze", func(_ context.Context, v writerunsapi.RunView, _ moduleapi.Person, phase writerunsapi.GatePhase) error {
		sawCapabilities = sawCapabilities || len(v.Capabilities) > 0
		sawTampered = sawTampered || slices.Contains(v.Capabilities, "tampered")
		switch gate[phase] {
		case "refuse":
			return errors.New("change freeze")
		case "panic":
			panic("a broken gate")
		}
		return nil
	})
	svc.OnTransition("failed", func(context.Context, writerunsapi.RunTransition) { t.Error("a failed module's subscriber ran") })
	svc.(interface{ Seal(...string) }).Seal("failed")

	ctx := context.Background()
	author := moduleapi.Person{ID: "riley@example.com", Email: "riley@example.com"}
	teammate := moduleapi.Person{ID: "teammate@example.com", Email: "teammate@example.com"}
	first, second := h.propose(t, "session-a", "agent-token"), h.propose(t, "session-b", "agent-token-b")
	run, err := svc.Get(ctx, first)
	if err != nil || run.Script != runTestScript || run.ApprovalHash == "" || run.Status != runspec.StatusProposed {
		t.Fatalf("Get = %+v, %v", run, err)
	}
	if _, err := svc.Get(ctx, second+100); !errors.Is(err, writerunsapi.ErrRunNotFound) {
		t.Fatalf("Get of an unknown run = %v", err)
	}
	if page, err := svc.List(ctx, writerunsapi.RunFilter{Before: second}); err != nil || len(page) != 1 ||
		page[0].ID != first || page[0].Script != "" {
		t.Fatalf("List below the newest run = %+v, %v", page, err)
	}
	if page, _ := svc.List(ctx, writerunsapi.RunFilter{Vessel: "session-b", Status: runspec.StatusProposed}); len(page) != 1 ||
		page[0].ID != second {
		t.Fatalf("List of session-b's proposals = %+v", page)
	}

	paused := runs.NewService(runs.NewDecider(h.store, runs.NewRegistry(nil), nil, moduletest.Authz{Maintenance: true}))
	registry, _ := writerunsapi.Use(fakeServices(h.host.Offered()))
	broken := runs.NewService(runs.NewDecider(h.store, registry, nil, moduletest.Authz{}))
	broken.Gate("broken", func(context.Context, writerunsapi.RunView, moduleapi.Person, writerunsapi.GatePhase) error {
		return nil
	})
	broken.Seal("broken")
	for name, tc := range map[string]struct {
		svc  writerunsapi.Runs
		do   func(writerunsapi.Runs) (writerunsapi.RunView, error)
		code string
	}{
		"no approval hash": {svc, func(s writerunsapi.Runs) (writerunsapi.RunView, error) {
			return s.Approve(ctx, first, author, "", false)
		}, "approval_hash"},
		"a stale approval hash": {svc, func(s writerunsapi.Runs) (writerunsapi.RunView, error) {
			return s.Approve(ctx, first, author, "deadbeef", false)
		}, "sha256_mismatch"},
		"a teammate approves": {svc, func(s writerunsapi.Runs) (writerunsapi.RunView, error) {
			return s.Approve(ctx, first, teammate, run.ApprovalHash, false)
		}, "not_author"},
		"a teammate rejects": {svc, func(s writerunsapi.Runs) (writerunsapi.RunView, error) {
			return s.Reject(ctx, first, teammate, "no")
		}, "not_author"},
		"maintenance": {paused, func(s writerunsapi.Runs) (writerunsapi.RunView, error) {
			return s.Approve(ctx, first, author, run.ApprovalHash, false)
		}, "maintenance"},
		"a gate refuses the approval": {svc, func(s writerunsapi.Runs) (writerunsapi.RunView, error) {
			gate[writerunsapi.GateApprove] = "refuse"
			defer clear(gate)
			return s.Approve(ctx, first, author, run.ApprovalHash, true)
		}, "gate"},
		"a failed module's gate": {broken, func(s writerunsapi.Runs) (writerunsapi.RunView, error) {
			v, err := s.Approve(ctx, first, author, run.ApprovalHash, false)
			if err == nil || !strings.Contains(err.Error(), "broken") {
				t.Errorf("a failed module's gate = %v, want a refusal naming it", err)
			}
			return v, err
		}, "gate"},
		"a gate panics": {svc, func(s writerunsapi.Runs) (writerunsapi.RunView, error) {
			gate[writerunsapi.GateApprove] = "panic"
			defer clear(gate)
			return s.Approve(ctx, first, author, run.ApprovalHash, false)
		}, "gate"},
	} {
		if _, err := tc.do(tc.svc); !hasCode(err, tc.code) {
			t.Errorf("%s = %v, want %s", name, err, tc.code)
		}
	}

	// A start the gate refuses leaves the grant standing, for the agent's own start once it allows it.
	gate[writerunsapi.GateStart] = "refuse"
	if v, err := svc.Approve(ctx, first, author, run.ApprovalHash, true); !hasCode(err, "gate") || v.Status != runspec.StatusApproved {
		t.Fatalf("Approve & run under a start gate = %+v, %v", v, err)
	}
	start := fmt.Sprintf(`{"runId":%d}`, first)
	if w := h.post(t, "/agent/run/start", "session-a", "agent-token", start); w.Code != http.StatusForbidden {
		t.Fatalf("the agent's start under a start gate = %d %s", w.Code, w.Body)
	}
	clear(gate)
	if w := h.post(t, "/agent/run/start", "session-a", "agent-token", start); w.Code != http.StatusOK {
		t.Fatalf("the agent's start = %d %s", w.Code, w.Body)
	}
	if v, err := svc.Reject(ctx, second, moduleapi.Person{ID: "admin@example.com"}, "not today"); err != nil ||
		v.Status != runspec.StatusRejected {
		t.Fatalf("an admin's Reject = %+v, %v", v, err)
	}
	if !sawCapabilities || sawTampered {
		t.Errorf("a gate saw capabilities %v, another gate's edit %v; want its own copy", sawCapabilities, sawTampered)
	}
	want := map[int64][]string{first: {"proposed", "approved", "running"}, second: {"proposed", "rejected"}}
	seen := map[int64][]string{}
	for range 5 {
		select {
		case tr := <-got:
			seen[tr.ID] = append(seen[tr.ID], tr.Status)
			if tr.ApprovalHash == "" || tr.AuthorID != author.ID {
				t.Errorf("transition = %+v", tr)
			}
			if tr.Status == runspec.StatusRejected {
				if stored, _ := h.store.Get(ctx, second); !tr.At.Equal(stored.UpdatedAt) {
					t.Errorf("rejection At = %v, want the committed %v", tr.At, stored.UpdatedAt)
				}
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("transitions = %v, want %v", seen, want)
		}
	}
	for id, statuses := range want {
		if len(seen[id]) != len(statuses) {
			t.Errorf("run %d transitions = %v, want %v in any order", id, seen[id], statuses)
		}
	}
	defer func() {
		if recover() == nil {
			t.Error("OnTransition after the seal did not panic")
		}
	}()
	svc.OnTransition("late", func(context.Context, writerunsapi.RunTransition) {})
}

func hasCode(err error, code string) bool {
	herr, ok := errors.AsType[*moduleapi.HTTPError](err)
	return ok && herr.Code == code
}

// fakeServices hands another module what write-runs offered.
type fakeServices map[string]any

func (fakeServices) Offer(string, any) {}

func (s fakeServices) Use(name string) (any, bool) { v, ok := s[name]; return v, ok }

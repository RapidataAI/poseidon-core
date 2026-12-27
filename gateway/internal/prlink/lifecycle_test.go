package prlink

import (
	"context"
	"slices"
	"sync"
	"testing"

	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
)

// End-to-end work-state lifecycle over a live Postgres: PR hooks and merge
// webhooks drive a vessel (and its tree) through review → done and back.
type mergeLog struct {
	mu  sync.Mutex
	evs []Merged
}

func (m *mergeLog) notify(_ context.Context, ev Merged) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.evs = append(m.evs, ev)
}

func (m *mergeLog) featureDone() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	n := 0
	for _, ev := range m.evs {
		if ev.FeatureDone {
			n++
		}
	}
	return n
}

func openPR(t *testing.T, h *testHarness, name, repo string, number int) {
	t.Helper()
	v, err := h.router.VesselByName(context.Background(), name)
	if err != nil || v == nil {
		t.Fatalf("vessel %s: %v", name, err)
	}
	if err := LinkVessel(context.Background(), h.router, nil, v, Request{Repo: repo, Number: number}); err != nil {
		t.Fatalf("link %s#%d: %v", repo, number, err)
	}
}

func closePR(t *testing.T, link func(context.Context, moduleapi.PREvent) error, repo string, number int, merged bool) {
	t.Helper()
	if err := link(context.Background(), moduleapi.PREvent{Repo: repo, Number: number, Action: "closed", Merged: merged}); err != nil {
		t.Fatalf("webhook %s#%d: %v", repo, number, err)
	}
}

func wantState(t *testing.T, h *testHarness, name string, want moduleapi.WorkState) {
	t.Helper()
	if got, _ := readStatus(t, h, name); got != want {
		t.Fatalf("%s work-state = %q, want %q", name, got, want)
	}
}

func TestLifecycle_TwoPRsMergedInSequence(t *testing.T) {
	h, name := setupPR(t, moduleapi.WorkBuilding, nil)
	repo := name + "/r"
	openPR(t, h, name, repo, 1)
	openPR(t, h, name, repo, 2)
	wantState(t, h, name, moduleapi.WorkReview)

	log := &mergeLog{}
	link := LinkPR(h.router, "", nil, log.notify)
	closePR(t, link, repo, 1, true)
	wantState(t, h, name, moduleapi.WorkReview)
	closePR(t, link, repo, 2, true)
	wantState(t, h, name, moduleapi.WorkDone)

	if len(log.evs) != 2 || log.evs[0].FeatureDone || log.evs[0].Settled || !log.evs[1].FeatureDone {
		t.Fatalf("merge notifications = %+v, want two with only the last featureDone or settled", log.evs)
	}
	// A redelivered merge fires nothing and keeps the vessel done.
	closePR(t, link, repo, 2, true)
	if len(log.evs) != 2 {
		t.Fatalf("redelivered merge notified again: %d events", len(log.evs))
	}
	wantState(t, h, name, moduleapi.WorkDone)
}

func TestLifecycle_ConcurrentMergesReachDone(t *testing.T) {
	h, name := setupPR(t, moduleapi.WorkBuilding, nil)
	repo := name + "/r"
	const n = 4
	for i := 1; i <= n; i++ {
		openPR(t, h, name, repo, i)
	}
	log := &mergeLog{}
	link := LinkPR(h.router, "", nil, log.notify)

	var wg sync.WaitGroup
	for i := 1; i <= n; i++ {
		wg.Add(1)
		go func(num int) {
			defer wg.Done()
			_ = link(context.Background(), moduleapi.PREvent{Repo: repo, Number: num, Action: "closed", Merged: true})
		}(i)
	}
	wg.Wait()

	for _, pr := range readPRs(t, h, name) {
		if pr.State != moduleapi.PRStateMerged {
			t.Fatalf("PR #%d state = %q after concurrent merges, want merged (lost update)", pr.Number, pr.State)
		}
	}
	wantState(t, h, name, moduleapi.WorkDone)
	if got := log.featureDone(); got != 1 {
		t.Fatalf("featureDone notifications = %d, want exactly 1", got)
	}
}

// A closed-unmerged PR next to a merged one is done; when every PR closed unmerged the vessel
// goes back to building, and neither closing announces a merge.
func TestLifecycle_ClosedUnmerged(t *testing.T) {
	for _, tc := range []struct {
		name   string
		merged []bool
		want   moduleapi.WorkState
	}{
		{"sibling of a merged PR", []bool{true, false}, moduleapi.WorkDone},
		{"all closed unmerged", []bool{false}, moduleapi.WorkBuilding},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, name := setupPR(t, moduleapi.WorkBuilding, nil)
			repo := name + "/r"
			for i := range tc.merged {
				openPR(t, h, name, repo, i+1)
			}
			log := &mergeLog{}
			link := LinkPR(h.router, "", nil, log.notify)
			for i, merged := range tc.merged {
				closePR(t, link, repo, i+1, merged)
			}
			wantState(t, h, name, tc.want)
			if len(log.evs) != slices.Index(tc.merged, false) {
				t.Fatalf("merge notifications = %+v", log.evs)
			}
		})
	}
}

func TestLifecycle_NextPROnDoneChatReturnsToReview(t *testing.T) {
	h, name := setupPR(t, moduleapi.WorkBuilding, nil)
	repo := name + "/r"
	openPR(t, h, name, repo, 1)
	link := LinkPR(h.router, "", nil, nil)
	closePR(t, link, repo, 1, true)
	wantState(t, h, name, moduleapi.WorkDone)

	openPR(t, h, name, repo, 2)
	wantState(t, h, name, moduleapi.WorkReview)
	closePR(t, link, repo, 2, true)
	wantState(t, h, name, moduleapi.WorkDone)
}

func TestLifecycle_OnlyAHumanPromptReopensDone(t *testing.T) {
	h, name := setupPR(t, moduleapi.WorkBuilding, nil)
	repo := name + "/r"
	openPR(t, h, name, repo, 1)
	closePR(t, LinkPR(h.router, "", nil, nil), repo, 1, true)
	wantState(t, h, name, moduleapi.WorkDone)

	for _, src := range []string{"review", "report-up", "child", "stakeholder"} {
		h.router.ReactivateOnUserPrompt(context.Background(), name, src)
		wantState(t, h, name, moduleapi.WorkDone)
	}
	h.router.ReactivateOnUserPrompt(context.Background(), name, "web")
	wantState(t, h, name, moduleapi.WorkBuilding)
}

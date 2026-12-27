package prlink

import (
	"context"
	"slices"
	"testing"

	"github.com/RapidataAI/poseidon-core/gateway/internal/productitems"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
)

func TestWorkStateFromPRs(t *testing.T) {
	pr := func(state string) productitems.PR {
		return productitems.PR{Repo: "a/b", State: state}
	}
	cases := []struct {
		name string
		cur  moduleapi.WorkState
		prs  []productitems.PR
		want moduleapi.WorkState
	}{
		{"open → review", moduleapi.WorkBuilding, []productitems.PR{pr("open")}, moduleapi.WorkReview},
		{"all merged → done", moduleapi.WorkReview, []productitems.PR{pr("merged"), pr("merged")}, moduleapi.WorkDone},
		{"closed unmerged → building", moduleapi.WorkReview, []productitems.PR{pr("closed")}, moduleapi.WorkBuilding},
		{"merged plus closed → done", moduleapi.WorkBuilding, []productitems.PR{pr("closed"), pr("merged"), pr("merged")}, moduleapi.WorkDone},
		{"sibling open stays review", moduleapi.WorkReview, []productitems.PR{pr("merged"), pr("open")}, moduleapi.WorkReview},
		{"no regression from done on re-fire", moduleapi.WorkDone, []productitems.PR{pr("merged")}, moduleapi.WorkDone},
		{"no PRs preserves current", moduleapi.WorkBuilding, nil, moduleapi.WorkBuilding},
		{"new PR after done re-opens review", moduleapi.WorkDone, []productitems.PR{pr("merged"), pr("open")}, moduleapi.WorkReview},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := workStateFromPRs(tc.cur, tc.prs); got != tc.want {
				t.Fatalf("workStateFromPRs(%q, %+v) = %q, want %q", tc.cur, tc.prs, got, tc.want)
			}
		})
	}
}

func TestEnsurePR(t *testing.T) {
	prs := []productitems.PR{{Provider: "github", Repo: "a/one", Number: 1, State: "open"}}
	got, ref := ensurePR(prs, "github", "a/one", 1)
	if len(got) != 1 || ref != &got[0] {
		t.Fatalf("ensurePR existing: len=%d ref=%p first=%p", len(got), ref, &got[0])
	}
	// Same repo+number on a different provider stays distinct.
	got, ref = ensurePR(got, "gitlab", "a/one", 1)
	if len(got) != 2 || ref.Provider != "gitlab" {
		t.Fatalf("ensurePR other provider: %+v ref=%+v", got, ref)
	}
	got, ref = ensurePR(got, "github", "a/two", 2)
	if len(got) != 3 || got[0].Repo != "a/one" || ref.Repo != "a/two" || ref.Number != 2 {
		t.Fatalf("ensurePR append: %+v ref=%+v", got, ref)
	}
}

func TestResolveEventPR(t *testing.T) {
	prs := []productitems.PR{{Provider: "github", Repo: "a/b", Branch: "feat/y"}}
	got, ref := resolveEventPR(prs, "github", "a/b", 9, "feat/y")
	if len(got) != 1 || ref != &got[0] {
		t.Fatalf("resolveEventPR branch fallback: len=%d", len(got))
	}
	prs = []productitems.PR{{Provider: "github", Repo: "a/b", Number: 9, Branch: "feat/y"}}
	got, ref = resolveEventPR(prs, "github", "a/b", 9, "feat/y")
	if len(got) != 1 || ref.Number != 9 {
		t.Fatalf("resolveEventPR number match: %+v", got)
	}
	// Different provider does not collide on (repo, number).
	got, ref = resolveEventPR(prs, "gitlab", "a/b", 9, "feat/y")
	if len(got) != 2 || ref.Provider != "gitlab" {
		t.Fatalf("resolveEventPR other provider: %+v", got)
	}
}

func TestOpenPRByBranch(t *testing.T) {
	prs := []productitems.PR{
		{Provider: "github", Repo: "a/b", Branch: "feat/x", State: "merged"},
		{Provider: "github", Repo: "a/b", Branch: "feat/y", State: "open"},
	}
	if ref := openPRByBranch(prs, "github", "a/b", "feat/x"); ref != nil {
		t.Fatalf("openPRByBranch should skip a merged PR, got %+v", ref)
	}
	if ref := openPRByBranch(prs, "gitlab", "a/b", "feat/y"); ref != nil {
		t.Fatalf("openPRByBranch should isolate providers, got %+v", ref)
	}
	if ref := openPRByBranch(prs, "github", "a/b", "feat/y"); ref == nil || ref.Branch != "feat/y" {
		t.Fatalf("openPRByBranch should match the open PR, got %+v", ref)
	}
}

func TestMatchers(t *testing.T) {
	candidates := []Candidate{
		{Name: "v1", PRs: []productitems.PR{{Provider: "github", Repo: "a/b", Number: 7, Branch: "feat/x", State: "open", SessionKey: "chat-fork"}}},
		{Name: "v2", PRs: []productitems.PR{{Provider: "gitlab", Repo: "a/b", Number: 7, Branch: "feat/x", State: "open", SessionKey: "chat-gl"}}},
		{Name: "v3", PRs: []productitems.PR{{Provider: "github", Repo: "c/d", Number: 0, Branch: "feat/u"}}},
		{Name: "v4", PRs: []productitems.PR{{Provider: "github", Repo: "a/b", Number: 8, Verified: false}}},
		{Name: "v5", PRs: []productitems.PR{{Provider: "github", Repo: "a/b", Number: 8, Verified: true, SessionKey: "chat-v5"}}},
	}
	if target := MatchTarget(candidates, "github", "a/b", 7); target.Vessel != "v1" || target.SessionKey != "chat-fork" {
		t.Fatalf("MatchTarget github = %+v, want v1/chat-fork", target)
	}
	if target := MatchTarget(candidates, "github", "a/b", 8); target.Vessel != "v5" || target.SessionKey != "chat-v5" {
		t.Fatalf("MatchTarget over an earlier unverified claim = %+v, want the verified v5", target)
	}
	if target := MatchTarget(candidates, "gitlab", "a/b", 7); target.Vessel != "v2" || target.SessionKey != "chat-gl" {
		t.Fatalf("MatchTarget gitlab = %+v, want v2/chat-gl", target)
	}
	if m := MatchTarget(candidates, "forgejo", "a/b", 7).Vessel; m != "" {
		t.Fatalf("MatchTarget other provider = %q, want empty", m)
	}
	if m := MatchTarget(candidates, "", "x/y", 99).Vessel; m != "" {
		t.Fatalf("MatchTarget unowned = %q, want empty", m)
	}
	if m := findVesselForPR(candidates, moduleapi.PREvent{Provider: "gitlab", Repo: "a/b", Number: 7, Action: "closed"}); m != "v2" {
		t.Fatalf("findVesselForPR gitlab = %q, want v2", m)
	}
	// Empty provider on legacy candidate matches any provider.
	if m := findVesselForPR(candidates, moduleapi.PREvent{Provider: "github", Repo: "c/d", Number: 12, Action: "opened", Branch: "feat/u"}); m != "v3" {
		t.Fatalf("findVesselForPR legacy branch fallback = %q, want v3", m)
	}
	if m := findVesselForPush(candidates, moduleapi.PushEvent{Provider: "gitlab", Repo: "a/b", Branch: "feat/x"}); m != "v2" {
		t.Fatalf("findVesselForPush gitlab = %q, want v2", m)
	}
	if m := findVesselForPush(candidates, moduleapi.PushEvent{Provider: "github", Repo: "x/y", Branch: "nope"}); m != "" {
		t.Fatalf("findVesselForPush unowned = %q, want empty", m)
	}
}

// Skipped unless POSEIDON_TEST_DATABASE_URL is set: the sweep sets are SQL over the PR rows.
func TestTrackedSweepSets(t *testing.T) {
	for _, tc := range []struct {
		name  string
		state string
		q     moduleapi.TrackedPRQuery
		want  bool
	}{
		{"in-org open, every owner", "open", moduleapi.TrackedPRQuery{Unmerged: true}, true},
		{"in-org closed, every owner", "closed", moduleapi.TrackedPRQuery{Unmerged: true}, true},
		{"in-org merged, every owner", "merged", moduleapi.TrackedPRQuery{Unmerged: true}, false},
		{"in-org open, outside its org", "open", moduleapi.TrackedPRQuery{OutsideOrg: "sweep-org"}, false},
		{"in-org open, outside another org", "open", moduleapi.TrackedPRQuery{OutsideOrg: "other-org"}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, name := setupPR(t, moduleapi.WorkReview, []productitems.PR{{Repo: "sweep-org/app", Number: 1, State: tc.state}})
			prs, err := Tracked(context.Background(), h.router, tc.q)
			if err != nil {
				t.Fatal(err)
			}
			got := slices.ContainsFunc(prs, func(p moduleapi.TrackedPR) bool { return p.Vessel == name })
			if got != tc.want {
				t.Fatalf("Tracked(%+v) lists %s = %v, want %v", tc.q, name, got, tc.want)
			}
		})
	}
}

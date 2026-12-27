package inbox

import (
	"context"
	"fmt"
	"slices"
	"testing"
	"time"

	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"
	"github.com/RapidataAI/poseidon-core/gateway/internal/vessel"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
)

const inboxOwner = "u-riley"

func ptrTime(t time.Time) *time.Time { return &t }

// TestBuildBucketing exercises the pure bucketer over fixtures: owner
// scoping and the per-bucket inclusion rules.
func TestBuildBucketing(t *testing.T) {
	vessels := []vesselFact{
		// Owned by riley, failed phase → blocked.
		{Name: "v-failed", OwnerID: "u-riley", Summary: "boom", Phase: string(poseidonv1alpha1.VesselPhaseFailed)},
		// Owned by riley, sole PR closed → blocked with PR coordinates.
		{Name: "v-closed-pr", OwnerID: "u-riley", Summary: "rejected", PRs: []prFact{{Repo: "example-org/x", Number: 9, State: "closed", URL: "https://gh/x/9"}}},
		// Owned by riley, merged PR → NOT blocked.
		{Name: "v-merged", OwnerID: "u-riley", Summary: "done", PRs: []prFact{{Repo: "example-org/x", Number: 8, State: "merged"}}},
		// Owned by riley, open PR → NOT blocked.
		{Name: "v-open", OwnerID: "u-riley", Summary: "wip", PRs: []prFact{{Repo: "example-org/x", Number: 7, State: "open"}}},
		// Owned by riley, one merged + one closed → NOT blocked: a single closed PR
		// alongside forward progress no longer pins the whole session.
		{Name: "v-merged-and-closed", OwnerID: "u-riley", Summary: "mixed", PRs: []prFact{{Repo: "example-org/x", Number: 5, State: "merged"}, {Repo: "example-org/x", Number: 6, State: "closed"}}},
		// Owned by riley, every PR closed → blocked (a genuine dead end).
		{Name: "v-all-closed", OwnerID: "u-riley", Summary: "dead end", PRs: []prFact{{Repo: "example-org/x", Number: 3, State: "closed"}, {Repo: "example-org/x", Number: 4, State: "closed", URL: "https://gh/x/4"}}},
		// Owned by riley, blocked but dismissed with the matching signature → suppressed.
		{Name: "v-dismissed", OwnerID: "u-riley", Summary: "acked", PRs: []prFact{{Repo: "example-org/x", Number: 2, State: "closed"}}, BlockDismissed: "closed:example-org/x#2"},
		// Owned by riley, dismissed for an OLD signature but a new closed PR joined →
		// re-surfaces (the stored signature no longer matches the live one).
		{Name: "v-dismiss-stale", OwnerID: "u-riley", Summary: "reblocked", PRs: []prFact{{Repo: "example-org/x", Number: 20, State: "closed"}, {Repo: "example-org/x", Number: 21, State: "closed"}}, BlockDismissed: "closed:example-org/x#20"},
	}
	b := build(inboxOwner, vessels, nil)

	blockedNames := map[string]Item{}
	for _, it := range b.Blocked {
		blockedNames[it.Vessel] = it
	}
	// Blocked: v-failed, v-closed-pr, v-all-closed, v-dismiss-stale. NOT blocked:
	// v-merged, v-open, v-merged-and-closed (progress), v-dismissed (acknowledged).
	if len(b.Blocked) != 4 {
		t.Fatalf("blocked: want 4 (v-failed, v-closed-pr, v-all-closed, v-dismiss-stale), got %+v", b.Blocked)
	}
	if _, ok := blockedNames["v-failed"]; !ok {
		t.Fatalf("blocked missing v-failed: %+v", b.Blocked)
	}
	if pr := blockedNames["v-closed-pr"]; pr.Repo != "example-org/x" || pr.Number != 9 || pr.URL != "https://gh/x/9" {
		t.Fatalf("closed-PR block missing PR coordinates: %+v", pr)
	}
	if _, ok := blockedNames["v-all-closed"]; !ok {
		t.Fatalf("blocked missing v-all-closed (every PR closed is a dead end): %+v", b.Blocked)
	}
	if _, ok := blockedNames["v-merged-and-closed"]; ok {
		t.Fatalf("v-merged-and-closed must not be blocked: a merged PR is forward progress: %+v", b.Blocked)
	}
	if _, ok := blockedNames["v-dismissed"]; ok {
		t.Fatalf("v-dismissed must be suppressed: the matching signature was acknowledged: %+v", b.Blocked)
	}
	if _, ok := blockedNames["v-dismiss-stale"]; !ok {
		t.Fatalf("v-dismiss-stale must re-surface: a new closed PR changed the signature: %+v", b.Blocked)
	}
}

// The vessel list arrives in informer-cache map order; every shuffle must bucket identically,
// newest chat first, with one chat's items side by side.
func TestBuildOrderIgnoresVesselScanOrder(t *testing.T) {
	at := func(h int) time.Time { return time.Date(2026, 11, 4, h, 0, 0, 0, time.UTC) }
	draft := func(n int) prFact { return prFact{Repo: "example-org/x", Number: n, State: "open", Draft: true} }
	vessels := []vesselFact{
		{Name: "v-old", Created: at(1), OwnerID: inboxOwner, Phase: string(poseidonv1alpha1.VesselPhaseFailed), PRs: []prFact{draft(1), draft(2)}},
		{Name: "v-new", Created: at(3), OwnerID: inboxOwner, Phase: string(poseidonv1alpha1.VesselPhaseFailed), PRs: []prFact{draft(5)}},
		{Name: "v-mid-b", Created: at(2), OwnerID: inboxOwner, Phase: string(poseidonv1alpha1.VesselPhaseFailed), PRs: []prFact{draft(4)}},
		{Name: "v-mid-a", Created: at(2), OwnerID: inboxOwner, Phase: string(poseidonv1alpha1.VesselPhaseFailed), PRs: []prFact{draft(3)}},
	}
	order := func(items []Item) (out []string) {
		for _, it := range items {
			out = append(out, fmt.Sprintf("%s#%d", it.Vessel, it.Number))
		}
		return out
	}
	want := build(inboxOwner, vessels, nil)
	if got := order(want.DraftPRs); !slices.Equal(got, []string{"v-new#5", "v-mid-a#3", "v-mid-b#4", "v-old#1", "v-old#2"}) {
		t.Fatalf("draft order = %v", got)
	}
	for _, perm := range [][]int{{3, 2, 1, 0}, {1, 3, 0, 2}, {2, 0, 3, 1}} {
		shuffled := make([]vesselFact, len(vessels))
		for i, j := range perm {
			shuffled[i] = vessels[j]
		}
		got := build(inboxOwner, shuffled, nil)
		for _, pair := range [][2][]Item{{got.Blocked, want.Blocked}, {got.DraftPRs, want.DraftPRs}} {
			if !slices.Equal(order(pair[0]), order(pair[1])) {
				t.Fatalf("perm %v: %v, want %v", perm, order(pair[0]), order(pair[1]))
			}
		}
	}
}

// TestBuildDraftPRs verifies the draft-PR bucket: an owner's own open draft is
// surfaced (with PR coordinates), while a ready (non-draft) PR, a closed/merged
// draft, and someone else's draft are all excluded.
func TestBuildDraftPRs(t *testing.T) {
	vessels := []vesselFact{
		// Owned by riley, open draft → surfaced with coordinates.
		{Name: "v-draft", OwnerID: "u-riley", Summary: "review my draft", PRs: []prFact{{Repo: "example-org/x", Number: 12, State: "open", Draft: true, URL: "https://gh/x/12", SessionKey: "k2"}}},
		// Owned by riley, open but already marked ready → NOT a draft.
		{Name: "v-ready", OwnerID: "u-riley", Summary: "ready", PRs: []prFact{{Repo: "example-org/x", Number: 13, State: "open", Draft: false}}},
		// Owned by riley, draft flag left over on a merged PR → excluded (not live).
		{Name: "v-merged-draft", OwnerID: "u-riley", Summary: "landed", PRs: []prFact{{Repo: "example-org/x", Number: 14, State: "merged", Draft: true}}},
		// Someone else's open draft → not in riley's inbox.
		{Name: "v-bob-draft", OwnerID: "u-bob", Summary: "bob's draft", PRs: []prFact{{Repo: "example-org/x", Number: 15, State: "open", Draft: true}}},
		// Hand-dismissed draft → gone; dismissal is per (repo, number), so #12 in example-org/x stays.
		{Name: "v-dismissed", OwnerID: inboxOwner, PRs: []prFact{{Repo: "example-org/y", Number: 12, State: "open", Draft: true}},
			DraftDismissed: map[string]bool{prKey("example-org/y", 12): true}},
	}

	b := build(inboxOwner, vessels, nil)

	if len(b.DraftPRs) != 1 {
		t.Fatalf("draftPRs: want 1 (v-draft), got %+v", b.DraftPRs)
	}
	it := b.DraftPRs[0]
	if it.Vessel != "v-draft" || it.Repo != "example-org/x" || it.Number != 12 || it.URL != "https://gh/x/12" || it.SessionKey != "k2" {
		t.Fatalf("draft PR coordinates wrong: %+v", it)
	}
	if it.Kind != KindDraftPR {
		t.Fatalf("draft PR kind: want %q, got %q", KindDraftPR, it.Kind)
	}
	if counts(b)[KindDraftPR] != 1 {
		t.Fatalf("draft PR count: want 1, got %d", counts(b)[KindDraftPR])
	}
}

// TestSignedOffDraftKeys pins the read-time reconciliation that heals a draft
// card whose PR moved on without the per-vessel mirror hearing about it, asked of
// the resolver in one batch: merged, closed and ready PRs are suppressed, while a
// still-open draft, a PR it cannot place and a non-draft mirror entry are not. A
// dismissed draft is never asked about: each ask can cost a GitHub call per poll.
func TestSignedOffDraftKeys(t *testing.T) {
	const repo = "example-org/example-api"
	cases := []struct {
		name      string
		resolved  *moduleapi.PRStatus // nil: the resolver cannot place it
		mirror    prFact
		dismissed bool
		suppress  bool
	}{
		{"still a draft", &moduleapi.PRStatus{State: "open", Draft: true}, prFact{State: "open", Draft: true}, false, false},
		{"merged", &moduleapi.PRStatus{State: "Merged"}, prFact{State: "open", Draft: true}, false, true},
		{"closed", &moduleapi.PRStatus{State: "closed"}, prFact{State: "open", Draft: true}, false, true},
		{"ready for review", &moduleapi.PRStatus{State: "open"}, prFact{State: "open", Draft: true}, false, true},
		{"unplaced", nil, prFact{State: "open", Draft: true}, false, false},
		{"not a draft in the mirror", &moduleapi.PRStatus{State: "open"}, prFact{State: "open"}, false, false},
		{"dismissed", &moduleapi.PRStatus{State: "merged"}, prFact{State: "open", Draft: true}, true, false},
	}
	v := vesselFact{Name: "v-draft", OwnerID: inboxOwner, DraftDismissed: map[string]bool{}}
	placed := map[moduleapi.PRRef]moduleapi.PRStatus{}
	asked := 0
	for i, tc := range cases {
		pr := tc.mirror
		pr.Repo, pr.Number = repo, i+1
		v.PRs = append(v.PRs, pr)
		if tc.dismissed {
			v.DraftDismissed[prKey(repo, i+1)] = true
		} else if pr.Draft {
			asked++
		}
		if tc.resolved != nil {
			placed[moduleapi.PRRef{Repo: repo, Number: i + 1}] = *tc.resolved
		}
	}
	var calls [][]moduleapi.PRRef
	svc := New(Config{DraftPRs: func(_ context.Context, refs []moduleapi.PRRef) map[moduleapi.PRRef]moduleapi.PRStatus {
		calls = append(calls, refs)
		return placed
	}})

	got := svc.signedOffDrafts(context.Background(), []vesselFact{v})

	if len(calls) != 1 || len(calls[0]) != asked {
		t.Fatalf("resolver calls = %v, want one asking every undismissed draft", calls)
	}
	if got := New(Config{}).signedOffDrafts(context.Background(), []vesselFact{v}); got != nil {
		t.Fatalf("signedOff without a resolver = %v, want nil: the mirror is trusted", got)
	}
	drafts := build(inboxOwner, []vesselFact{v}, got).DraftPRs
	for i, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got[prKey(repo, i+1)] != tc.suppress {
				t.Fatalf("signedOff[#%d] = %v, want %v", i+1, got[prKey(repo, i+1)], tc.suppress)
			}
			carded := slices.ContainsFunc(drafts, func(it Item) bool { return it.Number == i+1 })
			if want := tc.mirror.Draft && !tc.dismissed && !tc.suppress; carded != want {
				t.Fatalf("draft card for #%d = %v, want %v", i+1, carded, want)
			}
		})
	}
}

// TestBuildNeedsInput verifies the needs-input bucket: an owner's own waiting
// session surfaces (with its question as the reason), someone else's waiting
// session does not, and a non-waiting session is excluded.
func TestBuildNeedsInput(t *testing.T) {
	now := time.Now()
	vessels := []vesselFact{
		// Owned by riley, agent waiting on a dashboard question → surfaced.
		{Name: "v-asked", OwnerID: "u-riley", Summary: "which db?", Waiting: true, WaitReason: "Postgres or Mongo?", WaitAt: ptrTime(now)},
		// Owned by riley, mid-turn plan-review wait, no captured question → surfaced,
		// reason carried, no timestamp.
		{Name: "v-plan", OwnerID: "u-riley", Summary: "approve plan", Waiting: true, WaitReason: "approve the migration plan?"},
		// Someone else's waiting session → not in riley's inbox.
		{Name: "v-bob-asked", OwnerID: "u-bob", Summary: "bob's q", Waiting: true, WaitReason: "?"},
		// Owned by riley, not waiting → excluded.
		{Name: "v-idle", OwnerID: "u-riley", Summary: "cruising"},
	}

	b := build(inboxOwner, vessels, nil)

	if len(b.Questions) != 2 {
		t.Fatalf("questions: want 2 (v-asked, v-plan), got %+v", b.Questions)
	}
	byVessel := map[string]Item{}
	for _, it := range b.Questions {
		byVessel[it.Vessel] = it
		if it.Kind != KindQuestion {
			t.Fatalf("needs-input kind: want %q, got %q", KindQuestion, it.Kind)
		}
	}
	if it := byVessel["v-asked"]; it.Reason != "Postgres or Mongo?" || it.UpdatedAt == "" {
		t.Fatalf("v-asked item wrong: %+v", it)
	}
	if it := byVessel["v-plan"]; it.Reason != "approve the migration plan?" || it.UpdatedAt != "" {
		t.Fatalf("v-plan item wrong (activity-only wait carries no timestamp): %+v", it)
	}
	if _, ok := byVessel["v-bob-asked"]; ok {
		t.Fatalf("bob's waiting session must not be in riley's needs-input: %+v", b.Questions)
	}
	if counts(b)[KindQuestion] != 2 {
		t.Fatalf("needs-input count: want 2, got %d", counts(b)[KindQuestion])
	}
}

// TestParseDraftDismissAnnotations covers recovering the PR identity from the
// annotation value: the key is only a hash, so a value that isn't "repo#number"
// is ignored rather than guessed at.
func TestParseDraftDismissAnnotations(t *testing.T) {
	const pfx = vessel.DraftPRDismissAnnotationPrefix
	got := parseDraftDismissAnnotations(map[string]string{
		pfx + vessel.DraftPRHash("example-org/poseidon", 999): "example-org/poseidon#999",
		pfx + "aaaaaaaaaaaaaa":                                "example-org/poseidon#not-a-number",
		pfx + "bbbbbbbbbbbbbb":                                "#12",
		pfx + "cccccccccccccc":                                "example-org/poseidon",
		pfx + "dddddddddddddd":                                "example-org/poseidon#0",
		vessel.BlockedDismissAnnotation:                       "closed:example-org/x#2",
	})

	want := map[string]bool{prKey("example-org/poseidon", 999): true}
	if len(got) != len(want) {
		t.Fatalf("dismissed: want %v, got %v", want, got)
	}
	for k := range want {
		if !got[k] {
			t.Fatalf("dismissed missing %s: %v", k, got)
		}
	}
}

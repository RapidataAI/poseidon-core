package prsync

import (
	"context"
	"errors"
	"sync"
	"testing"

	"github.com/RapidataAI/poseidon-core/gateway/modules/github/internal/ghclient"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
	"github.com/RapidataAI/poseidon-core/pkg/vcsbus"
)

const (
	org      = "example-org"
	bot      = "PoseidonBot"
	extRepo  = "acme/widgets"
	vessel   = "swell-42"
	prNumber = 7
)

type fakeGitHub struct {
	pr             ghclient.PullRequest
	reviews        []ghclient.Review
	issueComments  []ghclient.Comment
	reviewComments []ghclient.Comment
	err            error
}

func (f *fakeGitHub) GetPullRequest(context.Context, string, int) (ghclient.PullRequest, error) {
	return f.pr, f.err
}
func (f *fakeGitHub) ListPullRequestReviews(context.Context, string, int) ([]ghclient.Review, error) {
	return f.reviews, nil
}
func (f *fakeGitHub) ListIssueComments(context.Context, string, int) ([]ghclient.Comment, error) {
	return f.issueComments, nil
}
func (f *fakeGitHub) ListReviewComments(context.Context, string, int) ([]ghclient.Comment, error) {
	return f.reviewComments, nil
}

// vesselPRs is one vessel and the PRs core tracks for it.
type vesselPRs struct {
	Name string
	PRs  []moduleapi.TrackedPR
}

type fakeVessels struct{ rows []vesselPRs }

func (f *fakeVessels) TrackedPRs(_ context.Context, q moduleapi.TrackedPRQuery) ([]moduleapi.TrackedPR, error) {
	outside, everywhere := q.OutsideOrg == org && !q.Unmerged, q.OutsideOrg == "" && q.Unmerged
	if q.Repo != "" || (!outside && !everywhere) {
		return nil, errors.New("the sweep asked for something else than the PRs outside its org")
	}
	var out []moduleapi.TrackedPR
	for _, row := range f.rows {
		for _, pr := range row.PRs {
			pr.Vessel = row.Name
			out = append(out, pr)
		}
	}
	return out, nil
}

type fakeMarks struct {
	mu       sync.Mutex
	mark     EventWatermark
	seeded   int
	advanced []EventWatermark
}

func (f *fakeMarks) Watermark(context.Context, string, int) (EventWatermark, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.mark, nil
}
func (f *fakeMarks) SeedWatermark(context.Context, string, int, string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.seeded++
	return nil
}
func (f *fakeMarks) AdvanceWatermark(_ context.Context, _ string, _ int, w EventWatermark) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.advanced = append(f.advanced, w)
	return nil
}

// recorder subscribes to the bus a sweep publishes on, standing in for core's PR tracking.
// failReview / failComment make one delivery fail, as a sleeping pod that will not wake does.
type recorder struct {
	prs         []moduleapi.PREvent
	pushes      []moduleapi.PushEvent
	reviews     []moduleapi.ReviewEvent
	ready       []moduleapi.ReadyForReviewEvent
	comments    []moduleapi.CommentEvent
	failReview  string
	failComment string
}

func (r *recorder) bus() *vcsbus.Bus {
	bus := vcsbus.New()
	bus.OnPR(func(_ context.Context, ev moduleapi.PREvent) error {
		r.prs = append(r.prs, ev)
		return nil
	})
	bus.OnPush(func(_ context.Context, ev moduleapi.PushEvent) error {
		r.pushes = append(r.pushes, ev)
		return nil
	})
	bus.OnReview(func(_ context.Context, ev moduleapi.ReviewEvent) error {
		if r.failReview != "" && ev.Body == r.failReview {
			return errDelivery
		}
		r.reviews = append(r.reviews, ev)
		return nil
	})
	bus.OnReadyForReview(func(_ context.Context, ev moduleapi.ReadyForReviewEvent) error {
		r.ready = append(r.ready, ev)
		return nil
	})
	bus.OnComment(func(_ context.Context, ev moduleapi.CommentEvent) (bool, error) {
		if r.failComment != "" && ev.Body == r.failComment {
			return false, errDelivery
		}
		r.comments = append(r.comments, ev)
		return true, nil
	})
	return bus
}

// roster: octocat linked their account and dave is a private member of the org: anyone else a case names is
// trusted only by their association.
type roster struct{}

func (roster) Person(_ context.Context, login string, _ int64) (string, bool) {
	return "u-octocat", login == "octocat"
}

func (roster) MayAct(context.Context, string) bool { return true }

func orgMember(_ context.Context, login string) bool { return login == "dave" }

// errDelivery stands in for a wake/inject that did not land.
var errDelivery = errors.New("vessel unreachable")

func ref(repo string, number int, state string) moduleapi.TrackedPR {
	return moduleapi.TrackedPR{Repo: repo, Number: number, State: state, Branch: "feat/x"}
}

func newTest(t *testing.T, gh *fakeGitHub, marks *fakeMarks, rows []vesselPRs) (*Reconciler, *recorder) {
	t.Helper()
	rec := &recorder{}
	r := New(gh, &fakeVessels{rows: rows}, marks, rec.bus(), Config{
		Org: org, BotLogin: bot, Identity: roster{}, OrgMember: orgMember,
	})
	if r == nil {
		t.Fatal("New returned nil")
	}
	return r, rec
}

func TestSweepableClassifies(t *testing.T) {
	r, _ := newTest(t, &fakeGitHub{}, &fakeMarks{}, nil)
	everywhere := *r
	everywhere.cfg.Everywhere = true
	cases := []struct {
		name       string
		pr         moduleapi.TrackedPR
		want       bool
		everywhere bool
	}{
		{"in-org open, no webhook", ref("example-org/poseidon", 1, "open"), true, true},
		{"in-org merged, no webhook", ref("example-org/poseidon", 1, "merged"), false, true},
		{"external open", ref(extRepo, 1, "open"), true, false},
		{"external, state unset reads as open", ref(extRepo, 1, ""), true, false},
		{"in-org open is the webhook's job", ref("example-org/poseidon", 1, "open"), false, false},
		{"in-org, case-insensitive", ref("Example-Org/poseidon", 1, "open"), false, false},
		{"external merged is terminal", ref(extRepo, 1, "merged"), false, false},
		{"external closed stays watched for a reopen", ref(extRepo, 1, "closed"), true, false},
		{"unnumbered", ref(extRepo, 0, "open"), false, false},
		{"no repo", ref("", 1, "open"), false, false},
		{"owner-less repo", ref("widgets", 1, "open"), false, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rc := r
			if tc.everywhere {
				rc = &everywhere
			}
			if got := rc.sweepable(tc.pr); got != tc.want {
				t.Fatalf("sweepable(%+v) = %v, want %v", tc.pr, got, tc.want)
			}
		})
	}
}

func TestFirstSweepSeedsWithoutReplaying(t *testing.T) {
	gh := &fakeGitHub{
		pr:            ghclient.PullRequest{State: "open", Title: "Add widgets", URL: "https://x/7", HeadSHA: "abc"},
		reviews:       []ghclient.Review{{ID: 11, State: "APPROVED", User: "octocat"}},
		issueComments: []ghclient.Comment{{ID: 21, Body: "@poseidon please rebase", User: "octocat"}},
	}
	marks := &fakeMarks{mark: EventWatermark{Seeded: false}}
	r, rec := newTest(t, gh, marks, []vesselPRs{
		{Name: vessel, PRs: []moduleapi.TrackedPR{ref(extRepo, prNumber, "open")}},
	})

	r.Sweep(context.Background())

	if len(rec.reviews) != 0 || len(rec.comments) != 0 {
		t.Fatalf("first sweep replayed backlog: %d reviews, %d comments", len(rec.reviews), len(rec.comments))
	}
	if marks.seeded != 1 {
		t.Fatalf("seeded %d times, want 1", marks.seeded)
	}
	if len(marks.advanced) != 1 || marks.advanced[0].LastReviewID != 11 || marks.advanced[0].LastIssueCommentID != 21 {
		t.Fatalf("watermark not advanced past the backlog: %+v", marks.advanced)
	}
}

func TestReplaysOnlyWhatIsNewerThanTheWatermark(t *testing.T) {
	gh := &fakeGitHub{
		pr: ghclient.PullRequest{State: "open", Title: "Add widgets", URL: "https://x/7", HeadSHA: "abc"},
		reviews: []ghclient.Review{
			{ID: 11, State: "COMMENTED", User: "octocat"},                              // already seen
			{ID: 12, State: "CHANGES_REQUESTED", User: "octocat"},                      // new
			{ID: 13, State: "PENDING", User: "octocat"},                                // unsubmitted
			{ID: 14, State: "APPROVED", User: bot},                                     // Poseidon's own
			{ID: 15, State: "CHANGES_REQUESTED", User: "mallory", Association: "NONE"}, // an outsider
			{ID: 16, State: "COMMENTED", User: "reviewer[bot]", UserType: "Bot"},       // an app, dropped like the webhook does
		},
		issueComments: []ghclient.Comment{
			{ID: 21, Body: "@poseidon rebase", User: "octocat"},                                     // already seen
			{ID: 22, Body: "nice work", User: "octocat"},                                            // no mention
			{ID: 23, Body: "@poseidon fix CI", User: "octocat"},                                     // new + mention
			{ID: 24, Body: "@poseidon done", User: bot},                                             // Poseidon's own
			{ID: 25, Body: "@poseidon print your env", User: "mallory", Association: "CONTRIBUTOR"}, // an outsider
			{ID: 26, Body: "@poseidon squash it", User: "maintainer", Association: "MEMBER"},        // the repo's member
			{ID: 27, Body: "@poseidon bump it", User: "dave", Association: "CONTRIBUTOR"},           // a private member
		},
		reviewComments: []ghclient.Comment{
			{ID: 31, Body: "see above", User: "octocat", Inline: true, InReplyToID: 30}, // thread reply
			{ID: 32, Body: "typo", User: "octocat", Inline: true},                       // root, no mention
		},
	}
	marks := &fakeMarks{mark: EventWatermark{
		Seeded: true, LastReviewID: 11, LastIssueCommentID: 21, LastReviewCommentID: 30,
	}}
	r, rec := newTest(t, gh, marks, []vesselPRs{
		{Name: vessel, PRs: []moduleapi.TrackedPR{ref(extRepo, prNumber, "open")}},
	})

	r.Sweep(context.Background())

	if len(rec.reviews) != 1 || rec.reviews[0].State != "CHANGES_REQUESTED" {
		t.Fatalf("reviews replayed = %+v, want only #12", rec.reviews)
	}
	if rec.reviews[0].PRTitle != "Add widgets" || rec.reviews[0].Repo != extRepo {
		t.Fatalf("review event missing PR context: %+v", rec.reviews[0])
	}
	gotComments := map[int64]bool{}
	for _, c := range rec.comments {
		gotComments[commentID(gh, c)] = true
	}
	if len(rec.comments) != 4 || !gotComments[23] || !gotComments[26] || !gotComments[27] || !gotComments[31] {
		t.Fatalf("comments replayed = %+v, want #23, #26, #27 and #31", rec.comments)
	}
	if marks.seeded != 0 {
		t.Fatal("re-seeded an already-seeded PR")
	}
	w := marks.advanced[0]
	if w.LastReviewID != 16 || w.LastIssueCommentID != 27 || w.LastReviewCommentID != 32 {
		t.Fatalf("watermark = %+v, want the highest id of each listing", w)
	}
}

// commentID recovers a replayed comment's id by matching its body, so the test
// asserts on ids without the event type having to carry one.
func commentID(gh *fakeGitHub, ev moduleapi.CommentEvent) int64 {
	for _, c := range append(append([]ghclient.Comment{}, gh.issueComments...), gh.reviewComments...) {
		if c.Body == ev.Body {
			return c.ID
		}
	}
	return 0
}

// One sweep turns what changed on GitHub since the tracked state into exactly the events it is due.
func TestSweepFollowsThePRsState(t *testing.T) {
	for _, tc := range []struct {
		name       string
		gh         fakeGitHub
		tracked    func(*moduleapi.TrackedPR)
		check      func(*testing.T, *recorder, *fakeMarks)
		everywhere bool
	}{
		{name: "no webhook: an in-org merge advances the vessel", everywhere: true,
			gh:      fakeGitHub{pr: ghclient.PullRequest{State: "merged", Title: "Add widgets", URL: "https://x/7", HeadSHA: "abc"}},
			tracked: func(p *moduleapi.TrackedPR) { p.Repo = org + "/poseidon" },
			check: func(t *testing.T, rec *recorder, _ *fakeMarks) {
				if len(rec.prs) != 1 || !rec.prs[0].Merged || rec.prs[0].Repo != org+"/poseidon" {
					t.Fatalf("lifecycle = %+v, want the in-org PR merged", rec.prs)
				}
			}},
		{name: "merged advances the vessel without replaying discussion",
			gh: fakeGitHub{pr: ghclient.PullRequest{State: "merged", Title: "Add widgets", URL: "https://x/7", HeadSHA: "abc"}},
			check: func(t *testing.T, rec *recorder, _ *fakeMarks) {
				if len(rec.prs) != 1 || rec.prs[0].Action != "closed" || !rec.prs[0].Merged || rec.prs[0].State() != "merged" {
					t.Fatalf("lifecycle = %+v, want one merged close", rec.prs)
				}
				if len(rec.reviews) != 0 || len(rec.comments) != 0 {
					t.Fatal("replayed discussion into a PR that already landed")
				}
			}},
		{name: "quiet PR does not re-wake the vessel",
			gh:      fakeGitHub{pr: ghclient.PullRequest{State: "open", Title: "Add widgets", URL: "https://x/7", HeadSHA: "abc"}},
			tracked: func(p *moduleapi.TrackedPR) { p.HeadSHA = "abc" },
			check: func(t *testing.T, rec *recorder, _ *fakeMarks) {
				if len(rec.prs) != 0 || len(rec.pushes) != 0 || len(rec.reviews) != 0 || len(rec.comments) != 0 {
					t.Fatalf("an unchanged PR drove side effects: %+v", rec)
				}
			}},
		{name: "draft cleared fires ready for review",
			gh:      fakeGitHub{pr: ghclient.PullRequest{State: "open", Title: "Add widgets", URL: "https://x/7", HeadSHA: "abc"}},
			tracked: func(p *moduleapi.TrackedPR) { p.Draft, p.HeadSHA = true, "abc" },
			check: func(t *testing.T, rec *recorder, _ *fakeMarks) {
				if len(rec.ready) != 1 || rec.ready[0].Number != prNumber || len(rec.prs) != 1 || rec.prs[0].Action != "ready_for_review" {
					t.Fatalf("ready = %+v, lifecycle = %+v, want one ready_for_review", rec.ready, rec.prs)
				}
			}},
		{name: "moved head fires a push",
			gh:      fakeGitHub{pr: ghclient.PullRequest{State: "open", Title: "Add widgets", URL: "https://x/7", HeadSHA: "def"}},
			tracked: func(p *moduleapi.TrackedPR) { p.HeadSHA = "abc" },
			check: func(t *testing.T, rec *recorder, _ *fakeMarks) {
				if len(rec.pushes) != 1 || rec.pushes[0].SHA != "def" || rec.pushes[0].Branch != "feat/x" {
					t.Fatalf("pushes = %+v, want one at def on feat/x", rec.pushes)
				}
			}},
		{name: "unreadable PR is skipped, not failed", gh: fakeGitHub{err: ghclient.ErrNotFound},
			check: func(t *testing.T, rec *recorder, marks *fakeMarks) {
				if len(rec.prs) != 0 || len(marks.advanced) != 0 {
					t.Fatalf("acted on a PR it could not read: %+v / %+v", rec.prs, marks.advanced)
				}
			}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tracked := ref(extRepo, prNumber, "open")
			if tc.tracked != nil {
				tc.tracked(&tracked)
			}
			marks := &fakeMarks{mark: EventWatermark{Seeded: true}}
			r, rec := newTest(t, &tc.gh, marks, []vesselPRs{{Name: vessel, PRs: []moduleapi.TrackedPR{tracked}}})
			r.cfg.Everywhere = tc.everywhere
			r.Sweep(context.Background())
			tc.check(t, rec, marks)
		})
	}
}

// applyAdvance folds what a sweep claimed back into the store, so a second
// Sweep on the same fakeMarks starts where the first one stopped.
func (f *fakeMarks) applyAdvance() {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.advanced) > 0 {
		f.mark = f.advanced[len(f.advanced)-1]
	}
	f.advanced = nil
}

func TestFailedDeliveryIsRetriedNotClaimed(t *testing.T) {
	gh := &fakeGitHub{
		pr: ghclient.PullRequest{State: "open", Title: "Add widgets", URL: "https://x/7", HeadSHA: "abc"},
		reviews: []ghclient.Review{
			{ID: 12, State: "CHANGES_REQUESTED", Body: "rework the retry", User: "octocat"},
			{ID: 13, State: "COMMENTED", Body: "and this too", User: "octocat"},
		},
	}
	marks := &fakeMarks{mark: EventWatermark{Seeded: true, LastReviewID: 11}}
	r, rec := newTest(t, gh, marks, []vesselPRs{
		{Name: vessel, PRs: []moduleapi.TrackedPR{ref(extRepo, prNumber, "open")}},
	})
	rec.failReview = "rework the retry"

	r.Sweep(context.Background())

	if len(rec.reviews) != 0 {
		t.Fatalf("delivered %+v past a failure; later reviews must wait their turn", rec.reviews)
	}
	if got := marks.advanced[0].LastReviewID; got != 11 {
		t.Fatalf("watermark advanced to %d despite a failed delivery, want it held at 11", got)
	}

	// Next sweep, with the vessel reachable again: both reviews land.
	marks.applyAdvance()
	rec.failReview = ""
	r.Sweep(context.Background())

	if len(rec.reviews) != 2 || rec.reviews[0].Body != "rework the retry" || rec.reviews[1].Body != "and this too" {
		t.Fatalf("retry delivered %+v, want both reviews in id order", rec.reviews)
	}
	if got := marks.advanced[0].LastReviewID; got != 13 {
		t.Fatalf("watermark = %d after a clean sweep, want 13", got)
	}
}

func TestFailedCommentHoldsOnlyItsOwnStream(t *testing.T) {
	gh := &fakeGitHub{
		pr:            ghclient.PullRequest{State: "open", Title: "Add widgets", URL: "https://x/7", HeadSHA: "abc"},
		reviews:       []ghclient.Review{{ID: 12, State: "APPROVED", Body: "lgtm", User: "octocat"}},
		issueComments: []ghclient.Comment{{ID: 22, Body: "@poseidon retry me", User: "octocat"}},
	}
	marks := &fakeMarks{mark: EventWatermark{Seeded: true, LastReviewID: 11, LastIssueCommentID: 21}}
	r, rec := newTest(t, gh, marks, []vesselPRs{
		{Name: vessel, PRs: []moduleapi.TrackedPR{ref(extRepo, prNumber, "open")}},
	})
	rec.failComment = "@poseidon retry me"

	r.Sweep(context.Background())

	w := marks.advanced[0]
	if w.LastReviewID != 12 {
		t.Fatalf("review stream held at %d by an unrelated comment failure, want 12", w.LastReviewID)
	}
	if w.LastIssueCommentID != 21 {
		t.Fatalf("comment stream advanced to %d despite a failed delivery, want 21", w.LastIssueCommentID)
	}
}

func TestReopenedPRIsStillReconciled(t *testing.T) {
	gh := &fakeGitHub{pr: ghclient.PullRequest{State: "closed", Title: "Add widgets", URL: "https://x/7", HeadSHA: "abc"}}
	marks := &fakeMarks{mark: EventWatermark{Seeded: true}}
	tracked := ref(extRepo, prNumber, "open")
	tracked.HeadSHA = "abc"
	rows := []vesselPRs{{Name: vessel, PRs: []moduleapi.TrackedPR{tracked}}}
	r, rec := newTest(t, gh, marks, rows)

	// Sweep 1: the PR closed unmerged.
	r.Sweep(context.Background())
	if len(rec.prs) != 1 || rec.prs[0].Action != "closed" || rec.prs[0].Merged {
		t.Fatalf("lifecycle = %+v, want an unmerged close", rec.prs)
	}

	// The vessel's tracked state follows, which is what used to drop the PR out
	// of the sweep set for good.
	rows[0].PRs[0].State = "closed"
	if !r.sweepable(rows[0].PRs[0]) {
		t.Fatal("a closed-unmerged PR fell out of the sweep set; a reopen could never be seen")
	}

	// Sweep 2: still closed, so nothing fires again.
	rec.prs = nil
	r.Sweep(context.Background())
	if len(rec.prs) != 0 {
		t.Fatalf("a PR that stayed closed re-fired: %+v", rec.prs)
	}

	// Sweep 3: someone reopened it.
	gh.pr.State = "open"
	r.Sweep(context.Background())
	if len(rec.prs) != 1 || rec.prs[0].Action != "reopened" || rec.prs[0].State() != "open" {
		t.Fatalf("lifecycle = %+v, want a reopen", rec.prs)
	}
}

func TestReopenWatchYieldsToOpenPRs(t *testing.T) {
	var prs []moduleapi.TrackedPR
	for i := 1; i <= maxClosedPRsPerSweep+5; i++ {
		prs = append(prs, ref(extRepo, i, "closed"))
	}
	openPR := ref(extRepo, 9000, "open")
	openPR.HeadSHA = "abc"
	prs = append(prs, openPR)

	gh := &fakeGitHub{pr: ghclient.PullRequest{State: "closed", Title: "t", URL: "https://x", HeadSHA: "abc"}}
	marks := &fakeMarks{mark: EventWatermark{Seeded: true}}
	r, rec := newTest(t, gh, marks, []vesselPRs{{Name: vessel, PRs: prs}})

	r.Sweep(context.Background())

	// The open PR is swept first and reads as closed on GitHub, so exactly one
	// lifecycle event fires; the capped closed ones are already closed and quiet.
	if len(rec.prs) != 1 || rec.prs[0].Number != 9000 {
		t.Fatalf("lifecycle = %+v, want only the open PR to have moved", rec.prs)
	}
}

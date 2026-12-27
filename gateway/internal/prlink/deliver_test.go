package prlink

import (
	"context"
	"strings"
	"testing"

	"github.com/RapidataAI/poseidon-core/gateway/internal/productitems"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
)

func testHints(ref moduleapi.PRRef) moduleapi.PRHints {
	return moduleapi.PRHints{
		ProviderName:  "ExampleVCS",
		ReadThreads:   "Run `vcs pr threads` to read inline comments.",
		Reply:         "reply with `vcs pr comment`.",
		RequestReview: "run `vcs pr request-review`.",
	}
}

func TestDeliverRoutesToOwningSession(t *testing.T) {
	h, name := setupPR(t, moduleapi.WorkReview, nil)
	repo := name + "/r"
	seedPRs(t, h, name, moduleapi.WorkReview, []productitems.PR{
		{Repo: repo, Number: 7, State: "open", Draft: true, SessionKey: "chat-fork"},
	})
	ctx := context.Background()
	for _, tc := range []struct {
		name  string
		send  func(d *recordingDeliverer, repo string, number int) error
		wants []string
	}{
		{"review", func(d *recordingDeliverer, repo string, n int) error {
			return DeliverReview(h.router, d, h.chats, testHints)(ctx, moduleapi.ReviewEvent{
				Repo: repo, Number: n, State: "changes_requested", Body: "please fix the cap", Reviewer: "bob", PRTitle: "Bump cap"})
		}, []string{"PR: " + repo + " PR#7", "Changes requested", "@bob", "please fix the cap", "vcs pr threads"}},
		{"comment", func(d *recordingDeliverer, repo string, n int) error {
			delivered, err := DeliverComment(h.router, d, h.chats, testHints)(ctx, moduleapi.CommentEvent{Repo: repo, Number: n, Commenter: "bob", Body: "please rename this"})
			if err == nil && delivered != (d.calls == 1) {
				t.Errorf("comment: delivered = %v with %d prompt(s)", delivered, d.calls)
			}
			return err
		}, []string{"please rename this", "vcs pr threads"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := &recordingDeliverer{}
			if err := tc.send(d, repo, 7); err != nil {
				t.Fatalf("deliver: %v", err)
			}
			if d.calls != 1 || d.vessel != name || d.session != "chat-fork" {
				t.Fatalf("delivery = %d call(s) to %q/%q, want 1 to %s/chat-fork", d.calls, d.vessel, d.session, name)
			}
			for _, want := range tc.wants {
				if !strings.Contains(d.prompt, want) {
					t.Fatalf("prompt missing %q:\n%s", want, d.prompt)
				}
			}
			unowned := &recordingDeliverer{}
			if err := tc.send(unowned, "x/y-unowned", 99); err != nil || unowned.calls != 0 {
				t.Fatalf("unowned PR: err %v, delivered %d time(s)", err, unowned.calls)
			}
		})
	}
}

func TestClaimedReviewAndCommentWakeNobody(t *testing.T) {
	h, name := setupPR(t, moduleapi.WorkReview, nil)
	repo := name + "/r"
	seedPRs(t, h, name, moduleapi.WorkReview, []productitems.PR{{Repo: repo, Number: 7, State: "open"}})
	d := &recordingDeliverer{}
	ctx := context.Background()
	if err := DeliverReview(h.router, d, h.chats, nil)(ctx, moduleapi.ReviewEvent{Repo: repo, Number: 7, State: "commented", Claimed: true}); err != nil {
		t.Fatal(err)
	}
	delivered, err := DeliverComment(h.router, d, h.chats, nil)(ctx, moduleapi.CommentEvent{Repo: repo, Number: 7, Inline: true, Claimed: true})
	if err != nil || !delivered || d.calls != 0 {
		t.Fatalf("claimed: delivered %v (%v), %d prompt(s), want counted as delivered and none sent", delivered, err, d.calls)
	}
}

func TestDeliverNotifiesWatchersWithParticipants(t *testing.T) {
	h, owner := setupPR(t, moduleapi.WorkReview, nil)
	repo := owner + "/r"
	seedPRs(t, h, owner, moduleapi.WorkReview, []productitems.PR{{Provider: "github", Repo: repo, Number: 7, State: "open"}})
	ctx := context.Background()

	addWatcher := func(suffix string) string {
		wName := owner + "-" + suffix
		v := vesWork(wName)
		id, err := h.chats.EnsureUser(ctx, v.Spec.OwnerEmail, v.Spec.OwnerName)
		if err != nil {
			t.Fatal(err)
		}
		v.Spec.OwnerID = id
		if err := h.router.K8s.Create(ctx, v); err != nil {
			t.Fatal(err)
		}
		res, err := WatchVessel(ctx, h.router, nil, v, WatchRequest{Provider: "github", Repo: repo, Number: 7})
		if err != nil || !res.Watching {
			t.Fatalf("WatchVessel(%s): res=%+v err=%v", wName, res, err)
		}
		return wName
	}
	w1 := addWatcher("w1")
	w2 := addWatcher("w2")

	// Claimed CHANGES_REQUESTED skips the owner (responder handles it) but still wakes both watchers with each other listed.
	d := &recordingDeliverer{}
	if err := DeliverReview(h.router, d, h.chats, testHints)(ctx, moduleapi.ReviewEvent{
		Provider: "github", Repo: repo, Number: 7, State: "changes_requested", Reviewer: "octocat", Claimed: true,
	}); err != nil {
		t.Fatal(err)
	}
	if len(d.deliveries) != 2 {
		t.Fatalf("claimed review deliveries = %d, want 2 watchers: %+v", len(d.deliveries), d.deliveries)
	}
	byVessel := map[string]string{}
	for _, del := range d.deliveries {
		byVessel[del.vessel] = del.prompt
	}
	for self, other := range map[string]string{w1: w2, w2: w1} {
		p := byVessel[self]
		for _, want := range []string{
			WatchedReviewPostedOpening,
			"PR owner session: " + owner + " (" + owner + "@example.com)",
			"Other watchers: " + other + " (" + other + "@example.com)",
			"responder is answering",
		} {
			if !strings.Contains(p, want) {
				t.Errorf("watcher %s prompt missing %q:\n%s", self, want, p)
			}
		}
		if strings.Contains(p, "Other watchers: "+self) {
			t.Errorf("watcher %s listed itself in Other watchers:\n%s", self, p)
		}
	}

	// Unclaimed review wakes owner (listing watchers) and both watchers.
	d2 := &recordingDeliverer{}
	if err := DeliverReview(h.router, d2, h.chats, testHints)(ctx, moduleapi.ReviewEvent{
		Provider: "github", Repo: repo, Number: 7, State: "approved", Reviewer: "octocat",
	}); err != nil {
		t.Fatal(err)
	}
	if len(d2.deliveries) != 3 {
		t.Fatalf("unclaimed review deliveries = %d, want 3 (owner + 2 watchers)", len(d2.deliveries))
	}
	if !strings.Contains(d2.deliveries[0].prompt, "Also watching this PR: "+w1) || !strings.Contains(d2.deliveries[0].prompt, w2) {
		t.Errorf("owner prompt missing watcher list:\n%s", d2.deliveries[0].prompt)
	}

	// Ready-for-review records without waking; comment fans out to owner and watchers.
	if err := RecordReadyForReview(h.router, h.chats)(ctx, moduleapi.ReadyForReviewEvent{
		Provider: "github", Repo: repo, Number: 7, PRTitle: "Ship",
	}); err != nil {
		t.Fatalf("ready-for-review record failed: %v", err)
	}
	d4 := &recordingDeliverer{}
	delivered, err := DeliverComment(h.router, d4, h.chats, testHints)(ctx, moduleapi.CommentEvent{
		Provider: "github", Repo: repo, Number: 7, Commenter: "octocat", Body: "check this",
	})
	if err != nil || !delivered || len(d4.deliveries) != 3 {
		t.Fatalf("comment deliveries = %d (delivered=%v err=%v), want 3", len(d4.deliveries), delivered, err)
	}
}

func TestBuildReviewPostedPrompt(t *testing.T) {
	hints := testHints(moduleapi.PRRef{Repo: "a/b", Number: 12})
	approved := buildReviewPostedPrompt(moduleapi.ReviewEvent{Repo: "a/b", Number: 12, State: "approved", Reviewer: "carol"}, hints, "")
	for _, want := range []string{"Approved", "no summary text", "Don't merge it yourself", "vcs pr threads"} {
		if !strings.Contains(approved, want) {
			t.Fatalf("approved prompt missing %q:\n%s", want, approved)
		}
	}
	changes := buildReviewPostedPrompt(moduleapi.ReviewEvent{Repo: "a/b", Number: 7, State: "changes_requested", Reviewer: "carol"}, hints, "")
	if strings.Contains(changes, "merge") || !strings.Contains(changes, "vcs pr request-review") || !strings.Contains(changes, "@carol") {
		t.Fatalf("changes-requested prompt must not merge and must re-request @carol:\n%s", changes)
	}
	// Neutral fallbacks contain no hardcoded gh CLI commands or module routes.
	neutral := buildReviewPostedPrompt(moduleapi.ReviewEvent{Repo: "a/b", Number: 12, State: "approved", Reviewer: "carol"}, moduleapi.PRHints{}, "")
	for _, forbidden := range []string{"gh pr", "gh api", "/agent/pull-request/merge"} {
		if strings.Contains(neutral, forbidden) {
			t.Fatalf("neutral prompt leaked %q:\n%s", forbidden, neutral)
		}
	}
}

func TestBuildEventText(t *testing.T) {
	for _, tc := range []struct{ got, want string }{
		{buildReviewEventText(moduleapi.ReviewEvent{
			Repo: "example-org/r", Number: 7, State: "approved",
			Reviewer: "bob", URL: "https://github.com/example-org/r/pull/7#pullrequestreview-1", Body: "ship it",
		}), "@bob approved [example-org/r#7](https://github.com/example-org/r/pull/7#pullrequestreview-1)\n> ship it"},
		{buildReviewEventText(moduleapi.ReviewEvent{
			Repo: "example-org/r", Number: 7, State: "changes_requested", Reviewer: "bob", PRURL: "https://github.com/example-org/r/pull/7",
		}), "@bob requested changes on [example-org/r#7](https://github.com/example-org/r/pull/7)"},
		{buildCommentEventText(moduleapi.CommentEvent{
			Repo: "example-org/r", Number: 3, Commenter: "ana", URL: "https://example.test/c", Inline: true, Path: "src/main.go", Body: "nit: rename this",
		}), "@ana commented on [example-org/r#3](https://example.test/c) (`src/main.go`)\n> nit: rename this"},
	} {
		if tc.got != tc.want {
			t.Errorf("event text = %q, want %q", tc.got, tc.want)
		}
	}
}

func TestEventExcerpt_CollapsesAndTruncates(t *testing.T) {
	if got := eventExcerpt("  \n "); got != "" {
		t.Fatalf("blank body excerpt = %q, want empty", got)
	}
	if got := eventExcerpt("line one\nline two"); got != "\n> line one line two" {
		t.Fatalf("multi-line excerpt = %q", got)
	}
	long := strings.Repeat("x", eventExcerptLen+10)
	got := eventExcerpt(long)
	if want := "\n> " + strings.Repeat("x", eventExcerptLen) + "…"; got != want {
		t.Fatalf("long excerpt = %d chars ending %q", len(got), got[len(got)-4:])
	}
}

func TestInjectedPromptsStartWithTheirOpenings(t *testing.T) {
	for opening, prompt := range map[string]string{
		ReviewPostedOpening:         buildReviewPostedPrompt(moduleapi.ReviewEvent{Repo: "o/r", Number: 1, State: "approved", Reviewer: "bob"}, moduleapi.PRHints{}, ""),
		CommentPostedOpening:        buildCommentPostedPrompt(moduleapi.CommentEvent{Repo: "o/r", Number: 1, Commenter: "ana", Body: "hi"}, moduleapi.PRHints{}, ""),
		MergedOpening:               buildMergedPrompt(Merged{PR: productitems.PR{Repo: "o/r", Number: 1}}),
		WatchedReviewPostedOpening:  buildWatchedReviewPostedPrompt(moduleapi.ReviewEvent{Repo: "o/r", Number: 1, State: "changes_requested", Reviewer: "bob"}, moduleapi.PRHints{}, ""),
		WatchedCommentPostedOpening: buildWatchedCommentPostedPrompt(moduleapi.CommentEvent{Repo: "o/r", Number: 1, Commenter: "ana", Body: "hi"}, moduleapi.PRHints{}, ""),
		WatchedMergedOpening:        buildWatchedTerminalPrompt(Merged{PR: productitems.PR{Repo: "o/r", Number: 1}}, ""),
		WatchedClosedOpening:        buildWatchedTerminalPrompt(Merged{PR: productitems.PR{Repo: "o/r", Number: 1}, Closed: true}, ""),
	} {
		if !strings.HasPrefix(prompt, opening) {
			t.Errorf("prompt does not start with %q:\n%s", opening, prompt)
		}
	}
}

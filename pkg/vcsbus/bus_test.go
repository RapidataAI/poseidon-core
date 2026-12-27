package vcsbus

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
)

func TestPublishRunsEverySubscriberInOrderAndJoinsErrors(t *testing.T) {
	bus := New()
	var got []string
	errA, errC := errors.New("a failed"), errors.New("c failed")
	bus.OnPR(func(context.Context, moduleapi.PREvent) error { got = append(got, "a"); return errA })
	bus.Scope("mod", nil).OnPR(func(context.Context, moduleapi.PREvent) error { got = append(got, "b"); return nil })
	bus.OnPR(func(context.Context, moduleapi.PREvent) error { got = append(got, "c"); return errC })

	err := bus.PublishPR(context.Background(), moduleapi.PREvent{Repo: "o/r", Number: 1})
	if !slices.Equal(got, []string{"a", "b", "c"}) {
		t.Fatalf("ran %v, want a, b, c in subscription order", got)
	}
	if !errors.Is(err, errA) || !errors.Is(err, errC) {
		t.Fatalf("err = %v, want both failures joined", err)
	}
}

func TestPublishCommentIsDeliveredWhenAnySubscriberDelivered(t *testing.T) {
	bus := New()
	ev := moduleapi.CommentEvent{Repo: "o/r", Number: 1}
	if delivered, err := bus.PublishComment(context.Background(), ev); delivered || err != nil {
		t.Fatalf("no subscribers: delivered=%v err=%v", delivered, err)
	}
	bus.OnComment(func(context.Context, moduleapi.CommentEvent) (bool, error) { return false, nil })
	bus.Scope("mod", nil).OnComment(func(context.Context, moduleapi.CommentEvent) (bool, error) { return true, nil })
	if delivered, err := bus.PublishComment(context.Background(), ev); !delivered || err != nil {
		t.Fatalf("delivered=%v err=%v, want delivered", delivered, err)
	}
}

func TestInactiveScopeHearsNothing(t *testing.T) {
	bus := New()
	active := false
	heard := 0
	bus.Scope("mod", func() bool { return active }).OnCheckSuiteCompleted(
		func(context.Context, moduleapi.CheckSuiteEvent) error { heard++; return nil })
	if bus.HearsCheckSuites() {
		t.Fatal("an inactive subscriber counts as listening")
	}
	_ = bus.PublishCheckSuiteCompleted(context.Background(), moduleapi.CheckSuiteEvent{})
	active = true
	if !bus.HearsCheckSuites() {
		t.Fatal("an active subscriber is not listening")
	}
	_ = bus.PublishCheckSuiteCompleted(context.Background(), moduleapi.CheckSuiteEvent{})
	if heard != 1 {
		t.Fatalf("heard %d events, want only the one published while active", heard)
	}
}

func TestPanickingSubscriberBecomesAnErrorAndTheRestStillRun(t *testing.T) {
	bus := New()
	ran := false
	bus.Scope("broken", nil).OnPush(func(context.Context, moduleapi.PushEvent) error { panic("boom") })
	bus.OnPush(func(context.Context, moduleapi.PushEvent) error { ran = true; return nil })
	err := bus.PublishPush(context.Background(), moduleapi.PushEvent{})
	if !ran || err == nil || !strings.Contains(err.Error(), "broken") {
		t.Fatalf("ran=%v err=%v, want the later subscriber run and the panic named", ran, err)
	}
}

func TestPRLinkedReachesItsSubscribersAndANilBusNobody(t *testing.T) {
	var nilBus *Bus
	if err := nilBus.PublishPRLinked(context.Background(), moduleapi.PRLinked{}); err != nil || nilBus.HearsCheckSuites() {
		t.Fatalf("a nil bus published: %v", err)
	}
	bus := New()
	var got moduleapi.PRLinked
	bus.Scope("mod", nil).OnPRLinked(func(_ context.Context, ev moduleapi.PRLinked) error { got = ev; return nil })
	want := moduleapi.PRLinked{Vessel: "v", Repo: "o/r", Number: 3, URL: "https://x/3",
		WaitsFor: []moduleapi.PRWait{{Repo: "o/api", Number: 2, Needs: moduleapi.PRNeedsMerged}}}
	if err := bus.PublishPRLinked(context.Background(), want); err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("got %+v err %v, want %+v", got, err, want)
	}
}

func TestSubscribingNilPanics(t *testing.T) {
	defer func() {
		if recover() == nil {
			t.Fatal("a nil subscriber was accepted")
		}
	}()
	New().OnReview(nil)
}

// A claim marks the event for every subscriber and counts a comment as delivered.
func TestClaimsMarkEventsForEverySubscriber(t *testing.T) {
	ctx := context.Background()
	for _, claim := range []bool{false, true} {
		bus := New()
		var review moduleapi.ReviewEvent
		var comment moduleapi.CommentEvent
		bus.OnReview(func(_ context.Context, ev moduleapi.ReviewEvent) error { review = ev; return nil })
		bus.OnComment(func(_ context.Context, ev moduleapi.CommentEvent) (bool, error) { comment = ev; return false, nil })
		mod := bus.Scope("mod", nil)
		mod.ClaimReviews(func(context.Context, moduleapi.ReviewEvent) (bool, error) { return claim, nil })
		mod.ClaimComments(func(context.Context, moduleapi.CommentEvent) (bool, error) { return claim, nil })
		if err := bus.PublishReview(ctx, moduleapi.ReviewEvent{ID: 7}); err != nil {
			t.Fatal(err)
		}
		delivered, err := bus.PublishComment(ctx, moduleapi.CommentEvent{ID: 8})
		if err != nil || delivered != claim || review.Claimed != claim || comment.Claimed != claim {
			t.Fatalf("claim %v: review claimed %v, comment claimed %v, delivered %v (%v)",
				claim, review.Claimed, comment.Claimed, delivered, err)
		}
	}
}

func TestPublishReviewRequestAndCommitCI(t *testing.T) {
	ctx := context.Background()
	bus := New()
	var gotRR moduleapi.ReviewRequestEvent
	var gotCI moduleapi.CommitCIEvent
	bus.Scope("mod", nil).OnReviewRequest(func(_ context.Context, ev moduleapi.ReviewRequestEvent) error {
		gotRR = ev
		return nil
	})
	bus.Scope("mod", nil).OnCommitCI(func(_ context.Context, ev moduleapi.CommitCIEvent) error {
		gotCI = ev
		return nil
	})

	wantRR := moduleapi.ReviewRequestEvent{
		Provider: "gitlab", Repo: "acme/api", Number: 12, Reviewer: "alice", TeamSlug: "core",
	}
	if err := bus.PublishReviewRequest(ctx, wantRR); err != nil || gotRR != wantRR {
		t.Fatalf("ReviewRequest got %+v err %v, want %+v", gotRR, err, wantRR)
	}
	wantCI := moduleapi.CommitCIEvent{
		Provider: "github", Repo: "acme/api", SHA: "abc123", Kind: "check_run",
		Name: "test", Status: "completed", Conclusion: "success", SuiteID: 9, PRNumbers: []int{12},
	}
	if err := bus.PublishCommitCI(ctx, wantCI); err != nil || gotCI.SHA != wantCI.SHA || !slices.Equal(gotCI.PRNumbers, wantCI.PRNumbers) {
		t.Fatalf("CommitCI got %+v err %v, want %+v", gotCI, err, wantCI)
	}
}

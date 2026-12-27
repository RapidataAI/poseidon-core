// Package vcsbus is the version-control event bus behind moduleapi.VCS: a provider
// adapter publishes pull-request, push, review, comment and CI events; subscribers react.
package vcsbus

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"runtime/debug"
	"sync"

	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
)

// Core owns the subscriptions made on the Bus itself rather than through Scope.
const Core = "core"

// Bus delivers each event to its subscribers in the order they subscribed. Through its
// embedded view it is core's moduleapi.VCS.
type Bus struct {
	view
	t topics
}

type topics struct {
	pr             topic[moduleapi.PREvent]
	push           topic[moduleapi.PushEvent]
	tag            topic[moduleapi.TagEvent]
	review         topic[moduleapi.ReviewEvent]
	reviewRequest  topic[moduleapi.ReviewRequestEvent]
	readyForReview topic[moduleapi.ReadyForReviewEvent]
	autoMerge      topic[moduleapi.AutoMergeEvent]
	comment        topic[moduleapi.CommentEvent]
	checkSuite     topic[moduleapi.CheckSuiteEvent]
	commitCI       topic[moduleapi.CommitCIEvent]
	pipelineRun    topic[moduleapi.PipelineRunEvent]
	pipelineJob    topic[moduleapi.PipelineJobEvent]
	prLinked       topic[moduleapi.PRLinked]
	prRecorded     topic[moduleapi.PRRecorded]
	reviewClaim    topic[moduleapi.ReviewEvent]
	commentClaim   topic[moduleapi.CommentEvent]
	prWaits        topic[moduleapi.PRLinked]
}

// New returns a Bus with no subscribers.
func New() *Bus {
	b := &Bus{}
	b.view = view{b: b, owner: Core}
	return b
}

var _ moduleapi.VCS = (*Bus)(nil)

// Scope is b as one subscriber sees it: its subscriptions carry owner and are skipped
// while active (nil: always) reports false.
func (b *Bus) Scope(owner string, active func() bool) moduleapi.VCS {
	return view{b: b, owner: owner, active: active}
}

// PublishPRLinked tells the PRLinked subscribers that core linked a PR; modules cannot
// publish it. A nil Bus tells nobody.
func (b *Bus) PublishPRLinked(ctx context.Context, ev moduleapi.PRLinked) error {
	if b == nil {
		return nil
	}
	_, err := b.t.prLinked.publish(ctx, ev)
	return err
}

// PublishPRWaits asks the ClaimPRWaits subscribers to record ev.WaitsFor; it errs unless one did.
func (b *Bus) PublishPRWaits(ctx context.Context, ev moduleapi.PRLinked) error {
	if b == nil || len(ev.WaitsFor) == 0 {
		return nil
	}
	recorded, err := b.t.prWaits.publish(ctx, ev)
	switch {
	case recorded:
		return nil
	case err == nil:
		return errors.New("no running module keeps merge order")
	}
	return err
}

// PublishPRRecorded tells the PRRecorded subscribers that core recorded a chat's PR state;
// modules cannot publish it. A nil Bus tells nobody.
func (b *Bus) PublishPRRecorded(ctx context.Context, ev moduleapi.PRRecorded) error {
	if b == nil {
		return nil
	}
	_, err := b.t.prRecorded.publish(ctx, ev)
	return err
}

// HearsPipelines reports whether an active subscriber wants CI pipeline runs and jobs.
func (b *Bus) HearsPipelines() bool {
	return b != nil && len(b.t.pipelineRun.live())+len(b.t.pipelineJob.live()) > 0
}

// HearsCheckSuites reports whether an active subscriber wants completed check suites.
func (b *Bus) HearsCheckSuites() bool { return b != nil && len(b.t.checkSuite.live()) > 0 }

// view is one owner's moduleapi.VCS over a Bus.
type view struct {
	b      *Bus
	owner  string
	active func() bool
}

func (v view) OnPR(fn func(context.Context, moduleapi.PREvent) error) {
	v.b.t.pr.add(v.owner, v.active, plain(fn))
}

func (v view) OnPush(fn func(context.Context, moduleapi.PushEvent) error) {
	v.b.t.push.add(v.owner, v.active, plain(fn))
}

func (v view) OnTag(fn func(context.Context, moduleapi.TagEvent) error) {
	v.b.t.tag.add(v.owner, v.active, plain(fn))
}

func (v view) OnReview(fn func(context.Context, moduleapi.ReviewEvent) error) {
	v.b.t.review.add(v.owner, v.active, plain(fn))
}

func (v view) OnReviewRequest(fn func(context.Context, moduleapi.ReviewRequestEvent) error) {
	v.b.t.reviewRequest.add(v.owner, v.active, plain(fn))
}

func (v view) OnReadyForReview(fn func(context.Context, moduleapi.ReadyForReviewEvent) error) {
	v.b.t.readyForReview.add(v.owner, v.active, plain(fn))
}

func (v view) OnAutoMerge(fn func(context.Context, moduleapi.AutoMergeEvent) error) {
	v.b.t.autoMerge.add(v.owner, v.active, plain(fn))
}

func (v view) OnComment(fn func(context.Context, moduleapi.CommentEvent) (bool, error)) {
	v.b.t.comment.add(v.owner, v.active, fn)
}

func (v view) OnCheckSuiteCompleted(fn func(context.Context, moduleapi.CheckSuiteEvent) error) {
	v.b.t.checkSuite.add(v.owner, v.active, plain(fn))
}

func (v view) OnCommitCI(fn func(context.Context, moduleapi.CommitCIEvent) error) {
	v.b.t.commitCI.add(v.owner, v.active, plain(fn))
}

func (v view) OnPipelineRun(fn func(context.Context, moduleapi.PipelineRunEvent) error) {
	v.b.t.pipelineRun.add(v.owner, v.active, plain(fn))
}

func (v view) OnPipelineJob(fn func(context.Context, moduleapi.PipelineJobEvent) error) {
	v.b.t.pipelineJob.add(v.owner, v.active, plain(fn))
}

func (v view) OnPRLinked(fn func(context.Context, moduleapi.PRLinked) error) {
	v.b.t.prLinked.add(v.owner, v.active, plain(fn))
}

func (v view) OnPRRecorded(fn func(context.Context, moduleapi.PRRecorded) error) {
	v.b.t.prRecorded.add(v.owner, v.active, plain(fn))
}

func (v view) ClaimReviews(fn func(context.Context, moduleapi.ReviewEvent) (bool, error)) {
	v.b.t.reviewClaim.add(v.owner, v.active, fn)
}

func (v view) ClaimComments(fn func(context.Context, moduleapi.CommentEvent) (bool, error)) {
	v.b.t.commentClaim.add(v.owner, v.active, fn)
}

func (v view) ClaimPRWaits(fn func(context.Context, moduleapi.PRLinked) (bool, error)) {
	v.b.t.prWaits.add(v.owner, v.active, fn)
}

func (v view) PublishPR(ctx context.Context, ev moduleapi.PREvent) error {
	return errorOnly(v.b.t.pr.publish(ctx, ev))
}

func (v view) PublishPush(ctx context.Context, ev moduleapi.PushEvent) error {
	return errorOnly(v.b.t.push.publish(ctx, ev))
}

func (v view) PublishTag(ctx context.Context, ev moduleapi.TagEvent) error {
	return errorOnly(v.b.t.tag.publish(ctx, ev))
}

// PublishReview asks the claimers first; a claimer's error still lets the subscribers hear it.
func (v view) PublishReview(ctx context.Context, ev moduleapi.ReviewEvent) error {
	claimed, cerr := v.b.t.reviewClaim.publish(ctx, ev)
	ev.Claimed = ev.Claimed || claimed
	return errors.Join(cerr, errorOnly(v.b.t.review.publish(ctx, ev)))
}

func (v view) PublishReviewRequest(ctx context.Context, ev moduleapi.ReviewRequestEvent) error {
	return errorOnly(v.b.t.reviewRequest.publish(ctx, ev))
}

func (v view) PublishReadyForReview(ctx context.Context, ev moduleapi.ReadyForReviewEvent) error {
	return errorOnly(v.b.t.readyForReview.publish(ctx, ev))
}

func (v view) PublishAutoMerge(ctx context.Context, ev moduleapi.AutoMergeEvent) error {
	return errorOnly(v.b.t.autoMerge.publish(ctx, ev))
}

// PublishComment counts a claimed comment as delivered, so the webhook summons nobody for it.
func (v view) PublishComment(ctx context.Context, ev moduleapi.CommentEvent) (bool, error) {
	claimed, cerr := v.b.t.commentClaim.publish(ctx, ev)
	ev.Claimed = ev.Claimed || claimed
	delivered, err := v.b.t.comment.publish(ctx, ev)
	return delivered || ev.Claimed, errors.Join(cerr, err)
}

func (v view) PublishCheckSuiteCompleted(ctx context.Context, ev moduleapi.CheckSuiteEvent) error {
	return errorOnly(v.b.t.checkSuite.publish(ctx, ev))
}

func (v view) PublishCommitCI(ctx context.Context, ev moduleapi.CommitCIEvent) error {
	return errorOnly(v.b.t.commitCI.publish(ctx, ev))
}

func (v view) PublishPipelineRun(ctx context.Context, ev moduleapi.PipelineRunEvent) error {
	return errorOnly(v.b.t.pipelineRun.publish(ctx, ev))
}

func (v view) PublishPipelineJob(ctx context.Context, ev moduleapi.PipelineJobEvent) error {
	return errorOnly(v.b.t.pipelineJob.publish(ctx, ev))
}

func errorOnly(_ bool, err error) error { return err }

// handler is one subscription. Every topic stores the comment shape; the others' bool
// is always false.
type handler[E any] struct {
	owner  string
	active func() bool
	fn     func(context.Context, E) (bool, error)
}

type topic[E any] struct {
	mu   sync.RWMutex
	subs []handler[E]
}

func plain[E any](fn func(context.Context, E) error) func(context.Context, E) (bool, error) {
	if fn == nil {
		return nil
	}
	return func(ctx context.Context, ev E) (bool, error) { return false, fn(ctx, ev) }
}

func (t *topic[E]) add(owner string, active func() bool, fn func(context.Context, E) (bool, error)) {
	if fn == nil {
		panic("vcsbus: " + owner + " subscribed a nil function")
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	t.subs = append(t.subs, handler[E]{owner: owner, active: active, fn: fn})
}

func (t *topic[E]) live() []handler[E] {
	t.mu.RLock()
	defer t.mu.RUnlock()
	out := make([]handler[E], 0, len(t.subs))
	for _, h := range t.subs {
		if h.active == nil || h.active() {
			out = append(out, h)
		}
	}
	return out
}

// publish runs every live subscriber, even after one failed or panicked, and joins
// their errors; delivered is true when any of them delivered.
func (t *topic[E]) publish(ctx context.Context, ev E) (delivered bool, err error) {
	var errs []error
	for _, h := range t.live() {
		ok, herr := h.call(ctx, ev)
		delivered = delivered || ok
		if herr != nil {
			errs = append(errs, herr)
		}
	}
	return delivered, errors.Join(errs...)
}

func (h handler[E]) call(ctx context.Context, ev E) (ok bool, err error) {
	defer func() {
		if r := recover(); r != nil {
			slog.ErrorContext(ctx, "vcsbus: subscriber panicked",
				"owner", h.owner, "panic", r, "stack", string(debug.Stack()))
			ok, err = false, fmt.Errorf("vcsbus: a subscriber of %s panicked: %v", h.owner, r)
		}
	}()
	return h.fn(ctx, ev)
}

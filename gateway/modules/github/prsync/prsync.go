// Package prsync replays GitHub pull-request activity that no webhook delivers.
// The GitHub App is installed on one organization, so a PR an agent opens in a
// repo outside it emits nothing: the owning vessel never learns the PR merged,
// never sees a review, and sits in `review` forever. This polls those PRs and
// publishes on the VCS bus what the webhook would have, so the same subscribers react.
package prsync

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/RapidataAI/poseidon-core/gateway/modules/github/internal/ghclient"
	"github.com/RapidataAI/poseidon-core/gateway/modules/github/webhook"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
	"github.com/RapidataAI/poseidon-core/pkg/obs"
)

// DefaultInterval is how often the external PRs are re-read. It trades GitHub
// budget against how long a merge or a review can sit unnoticed.
const DefaultInterval = 30 * time.Minute

// GitHub lifecycle words, matching what ghclient normalizes a PR's state to.
const (
	providerID  = "github"
	stateOpen   = "open"
	stateClosed = "closed"
	stateMerged = "merged"
)

// pull_request webhook actions. A separate vocabulary from the lifecycle words
// above, which two of them happen to coincide with.
const (
	actionClosed         = "closed"
	actionReopened       = "reopened"
	actionReadyForReview = "ready_for_review"
)

// maxClosedPRsPerSweep bounds the reopen watch. A closed-unmerged PR is polled
// only so a reopen is noticed, so it yields to every open PR and then stops.
const maxClosedPRsPerSweep = 50

// GitHub is the read surface one sweep needs, satisfied by *ghclient.Client.
type GitHub interface {
	GetPullRequest(ctx context.Context, repo string, number int) (ghclient.PullRequest, error)
	ListPullRequestReviews(ctx context.Context, repo string, number int) ([]ghclient.Review, error)
	ListIssueComments(ctx context.Context, repo string, number int) ([]ghclient.Comment, error)
	ListReviewComments(ctx context.Context, repo string, number int) ([]ghclient.Comment, error)
}

// Vessels enumerates the sweep set: every PR of the vessels holding a not-yet-merged PR
// outside the org (core's PR tracking, moduleapi.VCSProvider).
type Vessels interface {
	TrackedPRs(ctx context.Context, q moduleapi.TrackedPRQuery) ([]moduleapi.TrackedPR, error)
}

// Marks is the replay bookkeeping — how far each PR has already been replayed.
type Marks interface {
	Watermark(ctx context.Context, repo string, number int) (EventWatermark, error)
	SeedWatermark(ctx context.Context, repo string, number int, url string) error
	AdvanceWatermark(ctx context.Context, repo string, number int, w EventWatermark) error
}

// Config is what New needs beyond its collaborators.
type Config struct {
	// Org is the GitHub owner the App IS installed on; everything else is swept.
	Org string
	// Everywhere sweeps the PRs inside Org too, for a gateway that receives no webhook at all.
	Everywhere bool
	// BotLogin is Poseidon's own GitHub login, whose reviews and comments are
	// skipped so replaying an agent's own `gh pr comment` can't loop it.
	BotLogin string
	// Identity (the roster) and OrgMember admit a teammate on a repo outside the org, where
	// author_association never names them a member.
	Identity  webhook.GitHubIdentity
	OrgMember webhook.OrgMember
	Interval  time.Duration
	Log       *slog.Logger
}

// Reconciler polls external PRs and replays what webhooks would have delivered.
type Reconciler struct {
	gh      GitHub
	vessels Vessels
	marks   Marks
	events  moduleapi.VCS
	cfg     Config
}

// New builds a Reconciler publishing replays on events, or nil when a required dep is missing.
func New(gh GitHub, vessels Vessels, marks Marks, events moduleapi.VCS, cfg Config) *Reconciler {
	noScope := strings.TrimSpace(cfg.Org) == "" && !cfg.Everywhere
	if gh == nil || vessels == nil || marks == nil || events == nil || noScope {
		return nil
	}
	if cfg.Interval <= 0 {
		cfg.Interval = DefaultInterval
	}
	if cfg.Log == nil {
		cfg.Log = slog.Default()
	}
	return &Reconciler{gh: gh, vessels: vessels, marks: marks, events: events, cfg: cfg}
}

// Run sweeps once on boot — catching everything that landed while the gateway
// was down — then on every tick until ctx is cancelled.
func (r *Reconciler) Run(ctx context.Context) {
	if r == nil {
		return
	}
	r.cfg.Log.Info("external PR sweeper started",
		"org", r.cfg.Org, "everywhere", r.cfg.Everywhere, "interval", r.cfg.Interval)
	r.Sweep(ctx)

	ticker := time.NewTicker(r.cfg.Interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			r.Sweep(ctx)
		}
	}
}

// Sweep performs one pass over the PRs outside the org. Exported so a test
// drives a single pass without a ticker.
func (r *Reconciler) Sweep(ctx context.Context) {
	ctx = obs.WithCaller(ctx, obs.CallerPRSweep)
	q := moduleapi.TrackedPRQuery{Provider: providerID, OutsideOrg: r.cfg.Org, Unmerged: r.cfg.Everywhere}
	if r.cfg.Everywhere {
		q.OutsideOrg = ""
	}
	prs, err := r.vessels.TrackedPRs(ctx, q)
	if err != nil {
		r.cfg.Log.Error("external PR sweep: list vessels failed", "err", err)
		return
	}
	var open, closed []moduleapi.TrackedPR
	for _, pr := range prs {
		switch {
		case !r.sweepable(pr):
		case prState(pr) == stateOpen:
			open = append(open, pr)
		default:
			closed = append(closed, pr)
		}
	}
	if len(closed) > maxClosedPRsPerSweep {
		r.cfg.Log.Warn("external PR sweep: reopen watch capped",
			"closed", len(closed), "cap", maxClosedPRsPerSweep)
		closed = closed[:maxClosedPRsPerSweep]
	}

	for _, pr := range append(open, closed...) {
		if err := r.syncPR(ctx, pr.Vessel, pr); err != nil {
			r.cfg.Log.Error("external PR sweep: sync failed",
				"vessel", pr.Vessel, "repo", pr.Repo, "number", pr.Number, "err", err)
		}
	}
	r.cfg.Log.Info("external PR sweep finished", "open", len(open), "closed", len(closed))
}

// prState reads a tracked ref's lifecycle, treating the empty zero value as open
// — a ref linked before the webhook confirmed it carries no state yet.
func prState(pr moduleapi.TrackedPR) string {
	if pr.State == "" {
		return stateOpen
	}
	return pr.State
}

// sweepable reports whether a tracked PR is one GitHub will never webhook about:
// not yet merged, and owned by anyone but the org the App is installed on. Closed
// is included because a reopen arrives no more than a merge does.
func (r *Reconciler) sweepable(pr moduleapi.TrackedPR) bool {
	if pr.Repo == "" || pr.Number <= 0 {
		return false
	}
	if st := prState(pr); st != stateOpen && st != stateClosed {
		return false
	}
	owner, _, ok := strings.Cut(pr.Repo, "/")
	return ok && (r.cfg.Everywhere || !strings.EqualFold(owner, r.cfg.Org))
}

// syncPR brings one PR's tracked state up to date with GitHub and replays the
// reviews and comments that arrived since the last sweep.
func (r *Reconciler) syncPR(ctx context.Context, vessel string, tracked moduleapi.TrackedPR) error {
	live, err := r.gh.GetPullRequest(ctx, tracked.Repo, tracked.Number)
	if err != nil {
		if errors.Is(err, ghclient.ErrNotFound) {
			// Deleted, made private, or the gateway lost access. Nothing to replay and
			// nothing to correct, so leave the tracked state alone and say so.
			r.cfg.Log.Warn("external PR sweep: PR unreadable",
				"vessel", vessel, "repo", tracked.Repo, "number", tracked.Number)
			return nil
		}
		if errors.Is(err, ghclient.ErrNoCredential) {
			r.cfg.Log.Debug("external PR sweep: no GitHub credential for the repo's owner",
				"vessel", vessel, "repo", tracked.Repo, "number", tracked.Number)
			return nil
		}
		return err
	}

	r.replayLifecycle(ctx, vessel, tracked, live)
	if live.State != stateOpen {
		return nil
	}
	r.replayPush(ctx, tracked, live)
	return r.replayEvents(ctx, tracked, live)
}

func (r *Reconciler) replayLifecycle(
	ctx context.Context, vessel string, tracked moduleapi.TrackedPR, live ghclient.PullRequest,
) {
	if live.State == prState(tracked) && live.Draft == tracked.Draft {
		return
	}
	action := actionReopened
	if live.State != stateOpen {
		action = actionClosed
	} else if tracked.Draft && !live.Draft {
		action = actionReadyForReview
	}
	authorID := ""
	if r.cfg.Identity != nil && live.Author != "" {
		authorID, _ = r.cfg.Identity.Person(ctx, live.Author, 0)
	}
	ev := moduleapi.PREvent{
		Provider:      providerID,
		Repo:          tracked.Repo,
		Number:        tracked.Number,
		Action:        action,
		Merged:        live.State == stateMerged,
		Draft:         live.Draft,
		Branch:        tracked.Branch,
		URL:           live.URL,
		Author:        live.Author,
		AuthorID:      authorID,
		AuthorTrusted: live.Author != "" && webhook.Trusted(ctx, r.cfg.Identity, r.cfg.OrgMember, live.Author, 0, ""),
	}
	if err := r.events.PublishPR(ctx, ev); err != nil {
		r.cfg.Log.Error("external PR sweep: lifecycle link failed",
			"vessel", vessel, "repo", tracked.Repo, "number", tracked.Number, "err", err)
	} else {
		r.cfg.Log.Info("external PR sweep: replayed lifecycle", "vessel", vessel,
			"repo", tracked.Repo, "number", tracked.Number, "action", action, "state", live.State)
	}
	if tracked.Draft && !live.Draft && live.State == stateOpen {
		if err := r.events.PublishReadyForReview(ctx, moduleapi.ReadyForReviewEvent{
			Provider: providerID,
			Repo:     tracked.Repo,
			Number:   tracked.Number,
			Branch:   tracked.Branch,
			PRTitle:  live.Title,
			PRURL:    live.URL,
		}); err != nil {
			r.cfg.Log.Error("external PR sweep: ready-for-review link failed",
				"repo", tracked.Repo, "number", tracked.Number, "err", err)
		}
	}
}

func (r *Reconciler) replayPush(ctx context.Context, tracked moduleapi.TrackedPR, live ghclient.PullRequest) {
	if tracked.Branch == "" || live.HeadSHA == "" || live.HeadSHA == tracked.HeadSHA {
		return
	}
	if err := r.events.PublishPush(ctx, moduleapi.PushEvent{
		Provider: providerID,
		Repo:     tracked.Repo,
		Branch:   tracked.Branch,
		SHA:      live.HeadSHA,
	}); err != nil {
		r.cfg.Log.Error("external PR sweep: push link failed",
			"repo", tracked.Repo, "number", tracked.Number, "err", err)
	}
}

// replayEvents injects the reviews and comments newer than the PR's watermark.
// A PR the sweeper has never seen is only watermarked: a vessel woken with a
// year of backlog is worse than one that missed it, and a PR Poseidon opened is
// watermarked at creation, so nothing posted after that is lost.
func (r *Reconciler) replayEvents(ctx context.Context, tracked moduleapi.TrackedPR, live ghclient.PullRequest) error {
	mark, err := r.marks.Watermark(ctx, tracked.Repo, tracked.Number)
	if err != nil {
		return fmt.Errorf("read watermark: %w", err)
	}
	reviews, err := r.gh.ListPullRequestReviews(ctx, tracked.Repo, tracked.Number)
	if err != nil {
		return fmt.Errorf("list reviews: %w", err)
	}
	issueComments, err := r.gh.ListIssueComments(ctx, tracked.Repo, tracked.Number)
	if err != nil {
		return fmt.Errorf("list comments: %w", err)
	}
	reviewComments, err := r.gh.ListReviewComments(ctx, tracked.Repo, tracked.Number)
	if err != nil {
		return fmt.Errorf("list review comments: %w", err)
	}

	if !mark.Seeded {
		r.cfg.Log.Info("external PR sweep: seeding watermark, not replaying backlog",
			"repo", tracked.Repo, "number", tracked.Number,
			"reviews", len(reviews), "comments", len(issueComments)+len(reviewComments))
		if err := r.marks.SeedWatermark(ctx, tracked.Repo, tracked.Number, live.URL); err != nil {
			return fmt.Errorf("seed watermark: %w", err)
		}
		// Seeding deliberately claims the whole backlog: it is being skipped, not
		// delivered, so every id is "processed" and none may come back.
		return r.marks.AdvanceWatermark(ctx, tracked.Repo, tracked.Number, EventWatermark{
			Seeded:              true,
			LastReviewID:        maxID(mark.LastReviewID, reviews, func(v ghclient.Review) int64 { return v.ID }),
			LastIssueCommentID:  maxID(mark.LastIssueCommentID, issueComments, func(v ghclient.Comment) int64 { return v.ID }),
			LastReviewCommentID: maxID(mark.LastReviewCommentID, reviewComments, func(v ghclient.Comment) int64 { return v.ID }),
		})
	}

	next := EventWatermark{
		Seeded:              true,
		LastReviewID:        r.replayReviews(ctx, tracked, live, reviews, mark.LastReviewID),
		LastIssueCommentID:  r.replayComments(ctx, tracked, live, issueComments, mark.LastIssueCommentID),
		LastReviewCommentID: r.replayComments(ctx, tracked, live, reviewComments, mark.LastReviewCommentID),
	}
	return r.marks.AdvanceWatermark(ctx, tracked.Repo, tracked.Number, next)
}

// replayReviews injects the reviews newer than seen and returns how far the
// watermark may move. It stops at the first delivery failure and reports the id
// before it, so a transient failure is retried next sweep instead of being
// claimed and lost. A review that is filtered out (the bot's own, unsubmitted)
// counts as processed — nothing is owed for it.
func (r *Reconciler) replayReviews(
	ctx context.Context, tracked moduleapi.TrackedPR, live ghclient.PullRequest, reviews []ghclient.Review, seen int64,
) int64 {
	slices.SortFunc(reviews, func(a, b ghclient.Review) int { return cmp.Compare(a.ID, b.ID) })
	cursor := seen
	for _, rv := range reviews {
		if rv.ID <= seen {
			continue
		}
		if r.forwardableReview(ctx, tracked, rv) {
			if err := r.deliverReview(ctx, tracked, live, rv); err != nil {
				r.cfg.Log.Error("external PR sweep: review replay failed, will retry",
					"repo", tracked.Repo, "number", tracked.Number, "review", rv.ID, "err", err)
				return cursor
			}
		}
		cursor = rv.ID
	}
	return cursor
}

// replayComments is replayReviews for one comment listing — the two endpoints
// number their comments separately, so each carries its own watermark.
func (r *Reconciler) replayComments(
	ctx context.Context, tracked moduleapi.TrackedPR, live ghclient.PullRequest, comments []ghclient.Comment, seen int64,
) int64 {
	slices.SortFunc(comments, func(a, b ghclient.Comment) int { return cmp.Compare(a.ID, b.ID) })
	cursor := seen
	for _, c := range comments {
		if c.ID <= seen {
			continue
		}
		if r.forwardableComment(ctx, tracked, c) {
			if err := r.deliverComment(ctx, tracked, live, c); err != nil {
				r.cfg.Log.Error("external PR sweep: comment replay failed, will retry",
					"repo", tracked.Repo, "number", tracked.Number, "comment", c.ID, "err", err)
				return cursor
			}
		}
		cursor = c.ID
	}
	return cursor
}

// forwardableReview mirrors the pull_request_review webhook's filter: submitted
// reviews only, never a bot's, and only from a trusted actor.
func (r *Reconciler) forwardableReview(ctx context.Context, tracked moduleapi.TrackedPR, rv ghclient.Review) bool {
	if rv.User == "" || strings.EqualFold(rv.State, "PENDING") || r.isBot(rv.User, rv.UserType) {
		return false
	}
	return r.trusted(ctx, tracked, rv.User, rv.Association)
}

// forwardableComment mirrors the issue_comment / review_comment webhook's gate:
// an @poseidon mention, or a reply inside an inline thread the vessel is in, from a trusted actor.
func (r *Reconciler) forwardableComment(ctx context.Context, tracked moduleapi.TrackedPR, c ghclient.Comment) bool {
	if c.User == "" || r.isBot(c.User, c.UserType) {
		return false
	}
	if !webhook.MentionsBot(c.Body) && (!c.Inline || c.InReplyToID == 0) {
		return false
	}
	return r.trusted(ctx, tracked, c.User, c.Association)
}

func (r *Reconciler) trusted(ctx context.Context, tracked moduleapi.TrackedPR, login, association string) bool {
	if webhook.Trusted(ctx, r.cfg.Identity, r.cfg.OrgMember, login, 0, association) {
		return true
	}
	r.cfg.Log.Info("external PR sweep: dropping text from an untrusted actor",
		"repo", tracked.Repo, "number", tracked.Number, "login", login, "association", association)
	return false
}

// isBot is Poseidon's own login or any app: the webhook drops both, and an app can echo a stranger's text.
func (r *Reconciler) isBot(login, userType string) bool {
	return strings.EqualFold(userType, "Bot") || (r.cfg.BotLogin != "" && strings.EqualFold(login, r.cfg.BotLogin))
}

func (r *Reconciler) deliverReview(
	ctx context.Context, tracked moduleapi.TrackedPR, live ghclient.PullRequest, rv ghclient.Review,
) error {
	if err := r.events.PublishReview(ctx, moduleapi.ReviewEvent{
		Provider: providerID,
		ID:       rv.ID,
		ReviewID: strconv.FormatInt(rv.ID, 10),
		Repo:     tracked.Repo,
		Number:   tracked.Number,
		Branch:   tracked.Branch,
		State:    rv.State,
		Body:     rv.Body,
		Reviewer: rv.User,
		URL:      rv.URL,
		PRTitle:  live.Title,
		PRURL:    live.URL,
	}); err != nil {
		return err
	}
	r.cfg.Log.Info("external PR sweep: replayed review", "repo", tracked.Repo,
		"number", tracked.Number, "review", rv.ID, "state", rv.State, "reviewer", rv.User)
	return nil
}

func (r *Reconciler) deliverComment(
	ctx context.Context, tracked moduleapi.TrackedPR, live ghclient.PullRequest, c ghclient.Comment,
) error {
	idStr := strconv.FormatInt(c.ID, 10)
	inReplyStr, threadID := "", ""
	if c.InReplyToID != 0 {
		inReplyStr = strconv.FormatInt(c.InReplyToID, 10)
	}
	if c.Inline {
		threadID = cmp.Or(inReplyStr, idStr)
	}
	delivered, err := r.events.PublishComment(ctx, moduleapi.CommentEvent{
		Provider:    providerID,
		ID:          c.ID,
		CommentID:   idStr,
		ThreadID:    threadID,
		InReplyTo:   c.InReplyToID,
		InReplyToID: inReplyStr,
		Repo:        tracked.Repo,
		Number:      tracked.Number,
		PRTitle:     live.Title,
		PRURL:       live.URL,
		Commenter:   c.User,
		Body:        c.Body,
		URL:         c.URL,
		Inline:      c.Inline,
		Path:        c.Path,
	})
	if err != nil {
		return err
	}
	r.cfg.Log.Info("external PR sweep: replayed comment", "repo", tracked.Repo,
		"number", tracked.Number, "comment", c.ID, "commenter", c.User, "delivered", delivered)
	return nil
}

// maxID folds a listing's ids into the running watermark.
func maxID[T any](start int64, items []T, id func(T) int64) int64 {
	out := start
	for _, it := range items {
		if v := id(it); v > out {
			out = v
		}
	}
	return out
}

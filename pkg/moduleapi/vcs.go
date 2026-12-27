package moduleapi

import "context"

// A pull request's lifecycle, as PREvent.State reports it and core tracks a vessel's PRs.
const (
	PRStateOpen   = "open"
	PRStateClosed = "closed"
	PRStateMerged = "merged"
)

// PREvent is a pull request lifecycle or metadata update event.
type PREvent struct {
	Provider string // provider instance id ("github", "gitlab", ...)
	Repo     string // "owner/name" or "group/subgroup/name"
	Number   int
	Action   string // opened | closed | reopened | ready_for_review | synchronize | edited | converted_to_draft
	Merged   bool   // on a close: whether it merged
	Draft    bool
	Branch   string // head branch
	HeadSHA  string
	Title    string
	BaseRef  string
	URL      string
	// Body is the PR description; its `🔗 Session` link names the vessel that opened a
	// PR core never linked.
	Body string
	// Author is the VCS login that opened or acted on the PR, AuthorID the person who linked that
	// account ("" when nobody did); AuthorTrusted reports whether the provider verified the actor
	// as an authorized org/project member.
	Author        string
	AuthorID      string
	AuthorTrusted bool
	// ClosedByID is the person who linked the account that closed the PR unmerged ("" when nobody
	// did, or not a close); the vessel's owner closing it is a decision, not a dead end.
	ClosedByID string
}

// State folds Action and Merged into PRStateOpen, PRStateClosed or PRStateMerged.
func (e PREvent) State() string {
	switch {
	case e.Action == "closed" && e.Merged:
		return PRStateMerged
	case e.Action == "closed":
		return PRStateClosed
	default:
		return PRStateOpen
	}
}

// PushEvent is a branch tip moving to a new commit.
type PushEvent struct {
	Provider string
	Repo     string
	Branch   string // without refs/heads/
	SHA      string
	// DefaultBranch is the repo's default branch when the provider says, so a push to it
	// reads as a base move; "" when unknown (a replay).
	DefaultBranch string
}

// TagEvent is a tag pushed or moved to a commit.
type TagEvent struct {
	Provider string
	Repo     string
	Tag      string // without refs/tags/
	SHA      string
}

// ReviewEvent is a review submitted on a pull request.
type ReviewEvent struct {
	Provider string
	ID       int64  // numeric id when the provider uses ints; 0 otherwise
	ReviewID string // string id (supports non-numeric provider ids)
	Repo     string
	Number   int
	Branch   string
	State    string // approved | changes_requested | commented | dismissed
	Body     string
	Reviewer string // login
	URL      string // the review's
	PRTitle  string
	PRURL    string
	// Claimed is set by the bus when a ClaimReviews claimer answers the review itself, so core
	// records it in the opening chat without waking that chat.
	Claimed bool
}

// ReadyForReviewEvent is a pull request leaving draft.
type ReadyForReviewEvent struct {
	Provider string
	Repo     string
	Number   int
	Branch   string
	PRTitle  string
	PRURL    string
}

// AutoMergeEvent is auto-merge armed (Enabled) or cancelled on a pull request.
type AutoMergeEvent struct {
	Provider string
	Repo     string
	Number   int
	Enabled  bool
}

// ReviewRequestEvent is a reviewer or team requested or removed on a pull request.
type ReviewRequestEvent struct {
	Provider string
	Repo     string
	Number   int
	PRTitle  string
	PRURL    string
	Reviewer string // resolved user login
	TeamSlug string // optional team slug when team requested
	Removed  bool
}

// CommitCIEvent is an individual check run, commit status, or check suite update on a commit.
type CommitCIEvent struct {
	Provider   string
	Repo       string
	SHA        string
	Kind       string // check_run | commit_status | check_suite
	Name       string
	Status     string
	Conclusion string
	SuiteID    int64
	PRNumbers  []int
}

// CommentEvent is one comment on a pull request: in its conversation, or inline on a diff
// line (Inline, with the file in Path).
type CommentEvent struct {
	Provider  string
	ID        int64  // numeric comment id; 0 when non-numeric or unknown
	CommentID string // provider-neutral string comment id
	ThreadID  string // provider-neutral discussion/thread id (e.g. GitLab hex discussion id)
	Repo      string
	Number    int
	PRTitle   string
	PRURL     string
	Commenter string // login
	Body      string
	URL       string // the comment's
	Inline    bool
	Path      string
	// InReplyTo is the numeric parent comment id (0 for a thread root); InReplyToID holds
	// the string form for providers whose comment or discussion ids are non-numeric.
	InReplyTo   int64
	InReplyToID string
	// Claimed is set by the bus when a ClaimComments claimer answers the comment itself.
	Claimed bool
}

// CheckSuiteEvent is a CI check suite or pipeline aggregate completing on a commit.
type CheckSuiteEvent struct {
	Provider   string
	Repo       string
	SHA        string
	Conclusion string // success | failure | timed_out | cancelled | neutral | ...
	App        string // the CI system name
	PRNumbers  []int  // the pull requests the provider ties the commit to
}

// PipelineRunEvent is a CI pipeline or workflow execution requested, started or completed.
type PipelineRunEvent struct {
	Provider     string
	Repo         string
	PipelinePath string // e.g. ".github/workflows/build.yml" or ".gitlab-ci.yml"
	DisplayTitle string
	Status       string // requested | queued | in_progress | completed
	Conclusion   string // on completed: success | failure | cancelled | timed_out | ...
	URL          string
	RunID        string
	RunNumericID int64
}

// PipelineJobEvent is one job inside a CI pipeline run queued, started or completed.
type PipelineJobEvent struct {
	Provider     string
	Repo         string
	JobName      string
	Status       string // queued | in_progress | completed | waiting
	Conclusion   string
	URL          string
	CurrentStep  string
	RunID        string
	RunNumericID int64
	JobID        string
	JobNumericID int64
}

// PRLinked is core recording that a vessel opened a pull request (the /agent/pr hook or
// /agent/pr/open); only core publishes it. WaitsFor is set only by /agent/pr/open.
type PRLinked struct {
	Provider   string
	Vessel     string
	SessionKey string
	Repo       string
	Branch     string
	Number     int
	URL        string
	Verified   bool
	WaitsFor   []PRWait
}

// PRWait is a pull request the opened one must not merge before: named by Number, or by Branch
// while it is not open yet. Needs is PRNeedsMerged or PRNeedsDeployed.
type PRWait struct {
	Repo   string `json:"repo"`
	Number int    `json:"number,omitempty"`
	Branch string `json:"branch,omitempty"`
	Needs  string `json:"needs"`
}

const (
	PRNeedsMerged   = "merged"
	PRNeedsDeployed = "deployed"
)

// PRRecorded is core recording a pull request's state on the chat that opened it. Was is its
// state before ("" for a PR new to the chat); PRs is every PR that chat opened, after the change.
// Only core publishes it.
type PRRecorded struct {
	Chat ChatRef
	PR   PR
	Was  string
	PRs  []PR
}

// Settled reports whether none of prs is open and one merged; a PR no event confirmed counts as open.
func Settled(prs []PR) bool {
	merged := false
	for _, pr := range prs {
		switch pr.State {
		case PRStateMerged:
			merged = true
		case PRStateClosed:
		default:
			return false
		}
	}
	return merged
}

// VCS is core's version-control event bus: a provider adapter publishes, and core and modules subscribe.
type VCS interface {
	// The On methods subscribe during Provision only; a module that fails provisioning
	// never hears an event.
	OnPR(fn func(ctx context.Context, ev PREvent) error)
	OnPush(fn func(ctx context.Context, ev PushEvent) error)
	OnTag(fn func(ctx context.Context, ev TagEvent) error)
	OnReview(fn func(ctx context.Context, ev ReviewEvent) error)
	OnReviewRequest(fn func(ctx context.Context, ev ReviewRequestEvent) error)
	OnReadyForReview(fn func(ctx context.Context, ev ReadyForReviewEvent) error)
	OnAutoMerge(fn func(ctx context.Context, ev AutoMergeEvent) error)
	// OnComment's fn reports whether it handed the comment to a vessel.
	OnComment(fn func(ctx context.Context, ev CommentEvent) (delivered bool, err error))
	OnCheckSuiteCompleted(fn func(ctx context.Context, ev CheckSuiteEvent) error)
	OnCommitCI(fn func(ctx context.Context, ev CommitCIEvent) error)
	// OnPipelineRun and OnPipelineJob hear CI pipeline runs and jobs; a subscriber drops
	// what it does not follow without a database read.
	OnPipelineRun(fn func(ctx context.Context, ev PipelineRunEvent) error)
	OnPipelineJob(fn func(ctx context.Context, ev PipelineJobEvent) error)
	OnPRLinked(fn func(ctx context.Context, ev PRLinked) error)
	OnPRRecorded(fn func(ctx context.Context, ev PRRecorded) error)
	// ClaimReviews and ClaimComments run before every subscriber; one that answers the event
	// itself returns true, and the subscribers then hear it with Claimed set.
	ClaimReviews(fn func(ctx context.Context, ev ReviewEvent) (claimed bool, err error))
	ClaimComments(fn func(ctx context.Context, ev CommentEvent) (claimed bool, err error))
	// ClaimPRWaits hears each PRLinked that declares a WaitsFor; the module that keeps merge
	// order records it and returns true, or its error, which the opening agent is told.
	ClaimPRWaits(fn func(ctx context.Context, ev PRLinked) (recorded bool, err error))

	// The Publish methods call every subscriber in turn (core's first, then modules' in
	// boot order) and return their errors joined; one failing never skips the rest.
	PublishPR(ctx context.Context, ev PREvent) error
	PublishPush(ctx context.Context, ev PushEvent) error
	PublishTag(ctx context.Context, ev TagEvent) error
	PublishReview(ctx context.Context, ev ReviewEvent) error
	PublishReviewRequest(ctx context.Context, ev ReviewRequestEvent) error
	PublishReadyForReview(ctx context.Context, ev ReadyForReviewEvent) error
	PublishAutoMerge(ctx context.Context, ev AutoMergeEvent) error
	// PublishComment reports whether any subscriber delivered the comment.
	PublishComment(ctx context.Context, ev CommentEvent) (delivered bool, err error)
	PublishCheckSuiteCompleted(ctx context.Context, ev CheckSuiteEvent) error
	PublishCommitCI(ctx context.Context, ev CommitCIEvent) error
	PublishPipelineRun(ctx context.Context, ev PipelineRunEvent) error
	PublishPipelineJob(ctx context.Context, ev PipelineJobEvent) error
}

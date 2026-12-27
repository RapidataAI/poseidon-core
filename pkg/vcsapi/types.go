package vcsapi

import (
	"fmt"
	"strings"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
)

// PullRequest is a provider-neutral pull or merge request summary.
type PullRequest struct {
	Provider     string
	State        string // open | closed | merged
	Draft        bool
	Title        string
	URL          string
	HeadSHA      string
	HeadRef      string
	BaseRef      string
	Additions    int
	Deletions    int
	ChangedFiles int
	Mergeable    string // "" | mergeable | conflicting
	Body         string
	Author       string
	CreatedAt    time.Time
	MergeSHA     string
}

// PullRequestFile is one file touched by a pull/merge request diff.
type PullRequestFile struct {
	Path         string `json:"path"`
	PreviousPath string `json:"previousPath,omitempty"`
	Status       string `json:"status"`
	Additions    int    `json:"additions"`
	Deletions    int    `json:"deletions"`
	Patch        string `json:"patch,omitempty"`
}

// NewPullRequest and CreatedPullRequest are moduleapi's, which PROpener speaks too.
type (
	NewPullRequest     = moduleapi.NewPullRequest
	CreatedPullRequest = moduleapi.CreatedPullRequest
)

// PullRequestState is the state a PullRequestEdit moves a pull/merge request to.
type PullRequestState string

const (
	PullRequestOpen   PullRequestState = "open"
	PullRequestClosed PullRequestState = "closed"
)

// PullRequestEdit updates a pull/merge request's title, body and/or state and adds AddLabels; a nil
// field is left as it is.
type PullRequestEdit struct {
	Title     *string           `json:"title,omitempty"`
	Body      *string           `json:"body,omitempty"`
	State     *PullRequestState `json:"state,omitempty"`
	AddLabels []string          `json:"addLabels,omitempty"`
}

// ValidateState refuses a State other than PullRequestOpen or PullRequestClosed.
func (e PullRequestEdit) ValidateState() error {
	if e.State == nil || *e.State == PullRequestOpen || *e.State == PullRequestClosed {
		return nil
	}
	return fmt.Errorf("vcsapi: pull request state %q is neither open nor closed", *e.State)
}

// CICheck is one CI check, job, or status on a commit.
type CICheck struct {
	Name       string     `json:"name"`
	Status     string     `json:"status"`
	Conclusion string     `json:"conclusion,omitempty"`
	StartedAt  *time.Time `json:"startedAt,omitempty"`
	FinishedAt *time.Time `json:"finishedAt,omitempty"`
	URL        string     `json:"url,omitempty"`
	NeedsLabel string     `json:"needsLabel,omitempty"`
	Stuck      bool       `json:"stuck,omitempty"`
}

// AggregateCIState rolls individual checks into "", "pending", "success", or "failure".
func AggregateCIState(checks []CICheck) string {
	if len(checks) == 0 {
		return ""
	}
	hasPending, hasSuccess := false, false
	for _, c := range checks {
		if c.Stuck {
			return "failure"
		}
		if c.Status != "completed" {
			hasPending = true
			continue
		}
		switch strings.ToLower(c.Conclusion) {
		case "failure", "timed_out", "action_required", "startup_failure", "error":
			return "failure"
		case "success":
			hasSuccess = true
		case "neutral", "skipped", "cancelled", "stale", "":
		default:
			return "failure"
		}
	}
	if hasPending {
		return "pending"
	}
	if hasSuccess {
		return "success"
	}
	return "success"
}

// TreeEntry is one entry in a repository tree listing.
type TreeEntry struct {
	Path string `json:"path"`
	Type string `json:"type"`
	SHA  string `json:"sha"`
	Mode string `json:"mode"`
}

// FileCommit commits file additions/updates and deletions onto a branch.
type FileCommit struct {
	Base    string
	Branch  string
	Message string
	Files   map[string][]byte
	Deletes []string
}

// FileChange is one file write or deletion in a low-level commit.
type FileChange struct {
	Path    string
	Content []byte
	Delete  bool
}

// Image is a proxied image fetched from a VCS host.
type Image struct {
	Data        []byte
	ContentType string
	ETag        string
	NotModified bool
}

// MergeState describes mergeability, review decision, and permissions for a PR.
type MergeState struct {
	HeadSHA        string
	State          string // OPEN | CLOSED | MERGED
	Draft          bool
	Status         string
	ReviewDecision string
	Permission     string
	CanBypass      bool
	CanAutoMerge   bool
	CanCancelAuto  bool
	AutoMerge      *AutoMerge
	DefaultMethod  string
	Author         string
	Approved       bool
	LatestReviews  []LatestReview
}

// LatestReview is a writer's latest decisive review on a PR.
type LatestReview struct {
	Author string
	State  string // APPROVED | CHANGES_REQUESTED
	Commit string
}

// AutoMerge describes an armed auto-merge setting on a PR.
type AutoMerge struct {
	EnabledBy string
	Method    string
}

// Review is a submitted review on a pull/merge request.
type Review struct {
	ID          int64
	ReviewID    string
	State       string
	Body        string
	User        string
	UserType    string
	Association string
	URL         string
	CommitID    string
}

// Comment is a conversation or inline diff comment on a pull/merge request.
type Comment struct {
	ID          int64
	CommentID   string
	ThreadID    string
	Body        string
	User        string
	URL         string
	Path        string
	Inline      bool
	InReplyToID int64
	InReplyTo   string
	ReviewID    int64
	ReviewRef   string // provider-neutral string review id
	Line        int
	UserType    string
	Association string
	CreatedAt   time.Time
	UpdatedAt   time.Time
}

// FileViewedState is whether a reviewer has marked a PR file viewed.
type FileViewedState string

const (
	FileViewed    FileViewedState = "VIEWED"
	FileUnviewed  FileViewedState = "UNVIEWED"
	FileDismissed FileViewedState = "DISMISSED"
)

// ViewedFile is one file's viewed state for the viewer.
type ViewedFile struct {
	Path  string
	State FileViewedState
}

// PullRequestViewed is a PR's viewed-file map for the viewer.
type PullRequestViewed struct {
	HeadSHA   string
	Files     []ViewedFile
	Truncated bool
}

// ViewedChange toggles one file's viewed state.
type ViewedChange struct {
	Path   string
	Viewed bool
}

// CommitPullRequest is a PR associated with a commit.
type CommitPullRequest struct {
	Number  int
	State   string
	Author  string
	Title   string
	URL     string
	HeadRef string
	HeadSHA string
}

// RequestedReview is an open PR that asks one person for their review by name, not through a team.
type RequestedReview struct {
	Repo   string
	Number int
	Title  string
	URL    string
	Author string
}

// OpenPullRequest is an open PR listing entry.
type OpenPullRequest struct {
	Number  int
	Title   string
	URL     string
	HeadSHA string
	HeadRef string
	BaseRef string
	Draft   bool
}

// Comparison is the ahead/behind relationship between two refs.
type Comparison struct {
	Status   string
	AheadBy  int
	BehindBy int
}

// Tag is a Git tag name and target commit SHA.
type Tag struct {
	Name string
	SHA  string
}

// RangeCommit is one commit in a compare range.
type RangeCommit struct {
	SHA     string
	Message string
	Author  string
}

// CommitRange is a paginated comparison of commits between two refs.
type CommitRange struct {
	Status  string
	Total   int
	Commits []RangeCommit
}

// CheckRun is one CI check run on a commit.
type CheckRun struct {
	ID          int64
	Name        string
	HeadSHA     string
	Status      string
	Conclusion  string
	StartedAt   *time.Time
	CompletedAt *time.Time
	DetailsURL  string
	AppSlug     string
	SuiteID     int64
	PRNumbers   []int
}

// PipelineRun is one CI workflow/pipeline execution.
type PipelineRun struct {
	ID           string
	NumericID    int64
	DisplayTitle string
	Status       string
	Conclusion   string
	URL          string
	HeadSHA      string
	CreatedAt    time.Time
}

// PipelineJob is one job inside a CI pipeline run.
type PipelineJob struct {
	ID          string
	NumericID   int64
	RunID       string
	RunNumeric  int64
	RunAttempt  int
	HeadSHA     string
	Name        string
	Status      string
	Conclusion  string
	URL         string
	CurrentStep string
}

// Artifact is a downloadable build artifact from a CI pipeline run.
type Artifact struct {
	ID          string
	NumericID   int64
	Name        string
	SizeInBytes int64
	Expired     bool
	CreatedAt   time.Time
	ExpiresAt   time.Time
	RunID       string
	RunNumeric  int64
	HeadSHA     string
}

// Deployment describes a VCS deployment record to create.
type Deployment struct {
	Ref                   string
	Environment           string
	Description           string
	AutoMerge             bool
	RequiredContexts      []string
	ProductionEnvironment bool
	TransientEnvironment  bool
	// Payload is what the repo's deployment listeners read back (GitHub: github.event.deployment.payload).
	Payload map[string]string
}

// DeploymentStatus updates a deployment's state.
type DeploymentStatus struct {
	State          string
	Description    string
	EnvironmentURL string
	LogURL         string
	AutoInactive   bool
}

// CreatedRepo is the result of provisioning a new repository.
type CreatedRepo struct {
	FullName string
	HTMLURL  string
	CloneURL string
	Private  bool
}

// TokenOptions narrows a workload token mint.
type TokenOptions struct {
	ReadOnly bool
	Fresh    bool
}

// TokenSecret names a Kubernetes Secret where Publish stores workload tokens.
type TokenSecret struct {
	Name  string
	Owner *metav1.OwnerReference
}

// CommitAuthor is the git identity used for workload commits.
type CommitAuthor struct {
	Name  string `json:"name,omitempty"`
	Email string `json:"email,omitempty"`
}

// TokenSet is one workload's host-qualified short-lived VCS token bundle.
type TokenSet struct {
	Provider    string
	Host        string
	Username    string
	Primary     string
	ByNamespace map[string]string
	ExpiresAt   time.Time
	Env         map[string]string
}

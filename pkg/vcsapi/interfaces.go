package vcsapi

import (
	"context"
	"io"
	"time"

	"github.com/go-git/go-git/v5"
)

// Reader provides provider-neutral read access to repositories, PRs, reviews, and CI.
// It grows only with UnimplementedReader, which an implementation embeds.
type Reader interface {
	GetPullRequest(ctx context.Context, repo string, number int) (PullRequest, error)
	ListPullRequestFiles(ctx context.Context, repo string, number int) ([]PullRequestFile, error)
	ListPullRequestReviews(ctx context.Context, repo string, number int) ([]Review, error)
	ListIssueComments(ctx context.Context, repo string, number int) ([]Comment, error)
	ListReviewComments(ctx context.Context, repo string, number int) ([]Comment, error)
	OpenPullRequests(ctx context.Context, repo string) ([]OpenPullRequest, error)
	ReviewRequestsFor(ctx context.Context, login string) ([]RequestedReview, error)
	PullRequestsForCommit(ctx context.Context, repo, sha string) ([]CommitPullRequest, error)
	CommitAuthorLogin(ctx context.Context, repo, sha string) (string, error)
	CIRollup(ctx context.Context, repo, sha string) (string, []CICheck, error)
	CombinedCIState(ctx context.Context, repo, sha string) (string, error)
	Tree(ctx context.Context, repo, ref string) ([]TreeEntry, error)
	FileContent(ctx context.Context, repo, ref, path string) ([]byte, error)
	Tarball(ctx context.Context, repo, ref string) (io.ReadCloser, error)
	FetchImage(ctx context.Context, rawURL, ifNoneMatch string, limit int64) (Image, error)
	ResolveImageURL(rawURL, repo string) (upstreamURL string, ok bool)
	Contains(ctx context.Context, repo, base, head string) (bool, error)
	Compare(ctx context.Context, repo, base, head string) (Comparison, error)
	CommitSHA(ctx context.Context, repo, ref string) (string, error)
	Tags(ctx context.Context, repo string, n int) ([]Tag, error)
	CompareCommits(ctx context.Context, repo, base, head string, pages int) (CommitRange, error)
	OrgMember(ctx context.Context, org, login string) (bool, error)
	ListTeamMembers(ctx context.Context, org, slug string) ([]string, error)
	CheckRuns(ctx context.Context, repo, sha string) ([]CheckRun, error)
	SuiteCheckRuns(ctx context.Context, repo string, suite int64) ([]CheckRun, error)
	Job(ctx context.Context, repo string, id int64) (PipelineJob, error)
	RunArtifacts(ctx context.Context, repo string, run int64, name string) ([]Artifact, error)
	ArtifactZip(ctx context.Context, repo string, id int64) (io.ReadCloser, error)
}

// PersonVCS resolves a connected person's VCS account and client; credentials never leave the provider.
// Frozen: new behaviour comes as optional interfaces detected by type assertion.
type PersonVCS interface {
	// Account takes the person's moduleapi.Viewer.UserID; an email finds no connection.
	Account(ctx context.Context, userID string) (PersonAccount, error)
}

// PersonAccount is one person's authenticated VCS client and resolved login.
type PersonAccount struct {
	Client PersonClient
	Login  string
}

// PersonClient performs user-attributed VCS operations as one connected person.
// It grows only with UnimplementedPersonClient, which an implementation embeds.
type PersonClient interface {
	CreatePullRequest(ctx context.Context, repo string, pr NewPullRequest) (CreatedPullRequest, error)
	UpdatePullRequest(ctx context.Context, repo string, number int, edit PullRequestEdit) error
	FindOpenPullRequest(ctx context.Context, repo, branch string) (CreatedPullRequest, error)
	MarkPullRequestReadyForReview(ctx context.Context, repo string, number int) error
	MergeState(ctx context.Context, repo string, number int) (MergeState, error)
	MergePullRequest(ctx context.Context, repo string, number int, method, headSHA string) error
	EnableAutoMerge(ctx context.Context, repo string, number int, method, headSHA string) error
	DisableAutoMerge(ctx context.Context, repo string, number int) error
	ApprovePullRequest(ctx context.Context, repo string, number int, headSHA string) error
	RemoveReviewRequest(ctx context.Context, repo string, number int, login string) error
	ViewedFiles(ctx context.Context, repo string, number int) (PullRequestViewed, error)
	SetFilesViewed(ctx context.Context, repo string, number int, changes []ViewedChange) error
	CommitFiles(ctx context.Context, repo string, fc FileCommit) (string, error)
}

// GitSync is a PersonClient that also moves git history as its person; detect it by type assertion.
type GitSync interface {
	// FetchRepository fetches branch into the full local ref into (refs/…); PushRepository pushes
	// the full local ref from to branch, fast-forward only.
	FetchRepository(ctx context.Context, r *git.Repository, repo, branch, into string) error
	PushRepository(ctx context.Context, r *git.Repository, repo, from, branch string) error
}

// WorkloadTokens mints short-lived VCS tokens for a workload acting for a person, keyed by their users.id.
// It grows only with UnimplementedWorkloadTokens, which an implementation embeds.
type WorkloadTokens interface {
	// For takes the person's users.id (moduleapi.Viewer.UserID), opaque to the provider like every ownerID here.
	For(ctx context.Context, key, ownerID string, opt TokenOptions) (TokenSet, error)
	Publish(ctx context.Context, key, ownerID string, opt TokenOptions, s TokenSecret) (renewAt time.Time, err error)
	Revoke(ctx context.Context, key string) error
	Author(ctx context.Context, token string) CommitAuthor
	Explain(ctx context.Context, ownerID string, err error) string
}

// RepoWriter performs provider-bot repository mutations (commits, refs, repo creation).
// It grows only with UnimplementedRepoWriter, which an implementation embeds.
type RepoWriter interface {
	Commit(ctx context.Context, repo, parent, message string, files []FileChange) (string, error)
	UpdateRef(ctx context.Context, repo, branch, sha string) error
	CreateOrgRepo(ctx context.Context, org, name, description string, private bool) (CreatedRepo, error)
	AddCollaborator(ctx context.Context, repo, login, permission string) (invited bool, err error)
}

// CI dispatches and inspects provider CI pipelines and commit statuses.
// It grows only with UnimplementedCI, which an implementation embeds.
type CI interface {
	DispatchPipeline(ctx context.Context, repo, pipelinePath, ref string, inputs map[string]string) error
	PipelineRuns(ctx context.Context, repo, pipelinePath string, since time.Time) ([]PipelineRun, error)
	RunArtifacts(ctx context.Context, repo string, runID int64, name string) ([]Artifact, error)
	ArtifactZip(ctx context.Context, repo string, artifactID int64) (io.ReadCloser, error)
	RunJobs(ctx context.Context, repo string, runID int64) ([]PipelineJob, error)
	JobLogTail(ctx context.Context, repo string, jobID int64, maxBytes int64) (string, error)
	SetCommitStatus(ctx context.Context, repo, sha, state, statusContext, description string) error
}

// Deployments records deployment lifecycle events on the VCS host.
// It grows only with UnimplementedDeployments, which an implementation embeds.
type Deployments interface {
	CreateDeployment(ctx context.Context, repo string, d Deployment) (int64, error)
	SetDeploymentStatus(ctx context.Context, repo string, deploymentID int64, status DeploymentStatus) error
}

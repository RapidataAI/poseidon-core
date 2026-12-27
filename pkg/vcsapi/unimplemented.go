package vcsapi

import (
	"context"
	"io"
	"time"
)

// The Unimplemented* bases answer every method of one interface with ErrUnsupported and zero values.
// A provider embeds the base for each interface it implements, so a method added later doesn't break its build.

// UnimplementedReader is the embeddable base for a Reader.
type UnimplementedReader struct{}

var _ Reader = UnimplementedReader{}

func (UnimplementedReader) GetPullRequest(context.Context, string, int) (PullRequest, error) {
	return PullRequest{}, ErrUnsupported
}

func (UnimplementedReader) ListPullRequestFiles(context.Context, string, int) ([]PullRequestFile, error) {
	return nil, ErrUnsupported
}

func (UnimplementedReader) ListPullRequestReviews(context.Context, string, int) ([]Review, error) {
	return nil, ErrUnsupported
}

func (UnimplementedReader) ListIssueComments(context.Context, string, int) ([]Comment, error) {
	return nil, ErrUnsupported
}

func (UnimplementedReader) ListReviewComments(context.Context, string, int) ([]Comment, error) {
	return nil, ErrUnsupported
}

func (UnimplementedReader) OpenPullRequests(context.Context, string) ([]OpenPullRequest, error) {
	return nil, ErrUnsupported
}

func (UnimplementedReader) ReviewRequestsFor(context.Context, string) ([]RequestedReview, error) {
	return nil, ErrUnsupported
}

func (UnimplementedReader) PullRequestsForCommit(context.Context, string, string) ([]CommitPullRequest, error) {
	return nil, ErrUnsupported
}

func (UnimplementedReader) CommitAuthorLogin(context.Context, string, string) (string, error) {
	return "", ErrUnsupported
}

func (UnimplementedReader) CIRollup(context.Context, string, string) (string, []CICheck, error) {
	return "", nil, ErrUnsupported
}

func (UnimplementedReader) CombinedCIState(context.Context, string, string) (string, error) {
	return "", ErrUnsupported
}

func (UnimplementedReader) Tree(context.Context, string, string) ([]TreeEntry, error) {
	return nil, ErrUnsupported
}

func (UnimplementedReader) FileContent(context.Context, string, string, string) ([]byte, error) {
	return nil, ErrUnsupported
}

func (UnimplementedReader) Tarball(context.Context, string, string) (io.ReadCloser, error) {
	return nil, ErrUnsupported
}

func (UnimplementedReader) FetchImage(context.Context, string, string, int64) (Image, error) {
	return Image{}, ErrUnsupported
}

func (UnimplementedReader) ResolveImageURL(string, string) (string, bool) { return "", false }

func (UnimplementedReader) Contains(context.Context, string, string, string) (bool, error) {
	return false, ErrUnsupported
}

func (UnimplementedReader) Compare(context.Context, string, string, string) (Comparison, error) {
	return Comparison{}, ErrUnsupported
}

func (UnimplementedReader) CommitSHA(context.Context, string, string) (string, error) {
	return "", ErrUnsupported
}

func (UnimplementedReader) Tags(context.Context, string, int) ([]Tag, error) {
	return nil, ErrUnsupported
}

func (UnimplementedReader) CompareCommits(context.Context, string, string, string, int) (CommitRange, error) {
	return CommitRange{}, ErrUnsupported
}

func (UnimplementedReader) OrgMember(context.Context, string, string) (bool, error) {
	return false, ErrUnsupported
}

func (UnimplementedReader) ListTeamMembers(context.Context, string, string) ([]string, error) {
	return nil, ErrUnsupported
}

func (UnimplementedReader) CheckRuns(context.Context, string, string) ([]CheckRun, error) {
	return nil, ErrUnsupported
}

func (UnimplementedReader) SuiteCheckRuns(context.Context, string, int64) ([]CheckRun, error) {
	return nil, ErrUnsupported
}

func (UnimplementedReader) Job(context.Context, string, int64) (PipelineJob, error) {
	return PipelineJob{}, ErrUnsupported
}

func (UnimplementedReader) RunArtifacts(context.Context, string, int64, string) ([]Artifact, error) {
	return nil, ErrUnsupported
}

func (UnimplementedReader) ArtifactZip(context.Context, string, int64) (io.ReadCloser, error) {
	return nil, ErrUnsupported
}

// UnimplementedPersonClient is the embeddable base for a PersonClient.
type UnimplementedPersonClient struct{}

var _ PersonClient = UnimplementedPersonClient{}

func (UnimplementedPersonClient) CreatePullRequest(context.Context, string, NewPullRequest) (CreatedPullRequest, error) {
	return CreatedPullRequest{}, ErrUnsupported
}

func (UnimplementedPersonClient) UpdatePullRequest(context.Context, string, int, PullRequestEdit) error {
	return ErrUnsupported
}

func (UnimplementedPersonClient) FindOpenPullRequest(context.Context, string, string) (CreatedPullRequest, error) {
	return CreatedPullRequest{}, ErrUnsupported
}

func (UnimplementedPersonClient) MarkPullRequestReadyForReview(context.Context, string, int) error {
	return ErrUnsupported
}

func (UnimplementedPersonClient) MergeState(context.Context, string, int) (MergeState, error) {
	return MergeState{}, ErrUnsupported
}

func (UnimplementedPersonClient) MergePullRequest(context.Context, string, int, string, string) error {
	return ErrUnsupported
}

func (UnimplementedPersonClient) EnableAutoMerge(context.Context, string, int, string, string) error {
	return ErrUnsupported
}

func (UnimplementedPersonClient) DisableAutoMerge(context.Context, string, int) error {
	return ErrUnsupported
}

func (UnimplementedPersonClient) ApprovePullRequest(context.Context, string, int, string) error {
	return ErrUnsupported
}

func (UnimplementedPersonClient) RemoveReviewRequest(context.Context, string, int, string) error {
	return ErrUnsupported
}

func (UnimplementedPersonClient) ViewedFiles(context.Context, string, int) (PullRequestViewed, error) {
	return PullRequestViewed{}, ErrUnsupported
}

func (UnimplementedPersonClient) SetFilesViewed(context.Context, string, int, []ViewedChange) error {
	return ErrUnsupported
}

func (UnimplementedPersonClient) CommitFiles(context.Context, string, FileCommit) (string, error) {
	return "", ErrUnsupported
}

// UnimplementedWorkloadTokens is the embeddable base for WorkloadTokens.
type UnimplementedWorkloadTokens struct{}

var _ WorkloadTokens = UnimplementedWorkloadTokens{}

func (UnimplementedWorkloadTokens) For(context.Context, string, string, TokenOptions) (TokenSet, error) {
	return TokenSet{}, ErrUnsupported
}

func (UnimplementedWorkloadTokens) Publish(
	context.Context, string, string, TokenOptions, TokenSecret,
) (time.Time, error) {
	return time.Time{}, ErrUnsupported
}

func (UnimplementedWorkloadTokens) Revoke(context.Context, string) error { return ErrUnsupported }

func (UnimplementedWorkloadTokens) Author(context.Context, string) CommitAuthor {
	return CommitAuthor{}
}

func (UnimplementedWorkloadTokens) Explain(context.Context, string, error) string { return "" }

// UnimplementedRepoWriter is the embeddable base for a RepoWriter.
type UnimplementedRepoWriter struct{}

var _ RepoWriter = UnimplementedRepoWriter{}

func (UnimplementedRepoWriter) Commit(context.Context, string, string, string, []FileChange) (string, error) {
	return "", ErrUnsupported
}

func (UnimplementedRepoWriter) UpdateRef(context.Context, string, string, string) error {
	return ErrUnsupported
}

func (UnimplementedRepoWriter) CreateOrgRepo(context.Context, string, string, string, bool) (CreatedRepo, error) {
	return CreatedRepo{}, ErrUnsupported
}

func (UnimplementedRepoWriter) AddCollaborator(context.Context, string, string, string) (bool, error) {
	return false, ErrUnsupported
}

// UnimplementedCI is the embeddable base for a CI.
type UnimplementedCI struct{}

var _ CI = UnimplementedCI{}

func (UnimplementedCI) DispatchPipeline(context.Context, string, string, string, map[string]string) error {
	return ErrUnsupported
}

func (UnimplementedCI) PipelineRuns(context.Context, string, string, time.Time) ([]PipelineRun, error) {
	return nil, ErrUnsupported
}

func (UnimplementedCI) RunArtifacts(context.Context, string, int64, string) ([]Artifact, error) {
	return nil, ErrUnsupported
}

func (UnimplementedCI) ArtifactZip(context.Context, string, int64) (io.ReadCloser, error) {
	return nil, ErrUnsupported
}

func (UnimplementedCI) RunJobs(context.Context, string, int64) ([]PipelineJob, error) {
	return nil, ErrUnsupported
}

func (UnimplementedCI) JobLogTail(context.Context, string, int64, int64) (string, error) {
	return "", ErrUnsupported
}

func (UnimplementedCI) SetCommitStatus(context.Context, string, string, string, string, string) error {
	return ErrUnsupported
}

// UnimplementedDeployments is the embeddable base for Deployments.
type UnimplementedDeployments struct{}

var _ Deployments = UnimplementedDeployments{}

func (UnimplementedDeployments) CreateDeployment(context.Context, string, Deployment) (int64, error) {
	return 0, ErrUnsupported
}

func (UnimplementedDeployments) SetDeploymentStatus(context.Context, string, int64, DeploymentStatus) error {
	return ErrUnsupported
}

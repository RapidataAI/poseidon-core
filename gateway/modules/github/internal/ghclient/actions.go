package ghclient

import (
	"context"
	"fmt"
	"io"
	"net/url"
	"strconv"
	"time"
)

// artifactZipTimeout bounds one artifact download, which may run to hundreds of MiB.
const artifactZipTimeout = 10 * time.Minute

// CheckRun is one check run on a commit, as the Checks API lists it.
type CheckRun struct {
	ID          int64      `json:"id"`
	Name        string     `json:"name"`
	HeadSHA     string     `json:"head_sha"`
	Status      string     `json:"status"`
	Conclusion  string     `json:"conclusion"`
	StartedAt   *time.Time `json:"started_at"`
	CompletedAt *time.Time `json:"completed_at"`
	DetailsURL  string     `json:"details_url"`
	App         struct {
		Slug string `json:"slug"`
	} `json:"app"`
	CheckSuite struct {
		ID int64 `json:"id"`
	} `json:"check_suite"`
	PullRequests []struct {
		Number int `json:"number"`
	} `json:"pull_requests"`
}

// CheckRuns lists the latest check run of each name on commit sha, one page of 100.
func (c *Client) CheckRuns(ctx context.Context, repo, sha string) ([]CheckRun, error) {
	if repo == "" || sha == "" {
		return nil, fmt.Errorf("ghclient: repo and sha are required")
	}
	return c.checkRuns(ctx, fmt.Sprintf("%s/repos/%s/commits/%s/check-runs?filter=latest&per_page=100",
		c.baseURL, repo, url.PathEscape(sha)))
}

// SuiteCheckRuns lists the latest check run of each name in check suite id, one page of 100.
func (c *Client) SuiteCheckRuns(ctx context.Context, repo string, suite int64) ([]CheckRun, error) {
	if repo == "" || suite <= 0 {
		return nil, fmt.Errorf("ghclient: repo and a check suite id are required")
	}
	return c.checkRuns(ctx, fmt.Sprintf("%s/repos/%s/check-suites/%d/check-runs?filter=latest&per_page=100",
		c.baseURL, repo, suite))
}

func (c *Client) checkRuns(ctx context.Context, endpoint string) ([]CheckRun, error) {
	var out struct {
		CheckRuns []CheckRun `json:"check_runs"`
	}
	if err := c.condGetJSON(ctx, endpoint, &out); err != nil {
		return nil, err
	}
	return out.CheckRuns, nil
}

// Job is one Actions job. Its id is its check run's, and RunAttempt the attempt it belongs to.
type Job struct {
	ID         int64  `json:"id"`
	RunID      int64  `json:"run_id"`
	RunAttempt int    `json:"run_attempt"`
	HeadSHA    string `json:"head_sha"`
	Name       string `json:"name"`
	Status     string `json:"status"`
	Conclusion string `json:"conclusion"`
}

// Job reads one Actions job of repo.
func (c *Client) Job(ctx context.Context, repo string, id int64) (Job, error) {
	if repo == "" || id <= 0 {
		return Job{}, fmt.Errorf("ghclient: repo and a job id are required")
	}
	var job Job
	if err := c.getJSON(ctx, fmt.Sprintf("%s/repos/%s/actions/jobs/%d", c.baseURL, repo, id), &job); err != nil {
		return Job{}, err
	}
	return job, nil
}

// Artifact is one artifact an Actions run uploaded.
type Artifact struct {
	ID          int64     `json:"id"`
	Name        string    `json:"name"`
	SizeInBytes int64     `json:"size_in_bytes"`
	Expired     bool      `json:"expired"`
	CreatedAt   time.Time `json:"created_at"`
	ExpiresAt   time.Time `json:"expires_at"`
	WorkflowRun struct {
		ID      int64  `json:"id"`
		HeadSHA string `json:"head_sha"`
	} `json:"workflow_run"`
}

// RunArtifacts lists run's artifacts named name, across all its attempts, one page of 100.
func (c *Client) RunArtifacts(ctx context.Context, repo string, run int64, name string) ([]Artifact, error) {
	if repo == "" || run <= 0 || name == "" {
		return nil, fmt.Errorf("ghclient: repo, a run id and an artifact name are required")
	}
	var out struct {
		Artifacts []Artifact `json:"artifacts"`
	}
	if err := c.getJSON(ctx, fmt.Sprintf("%s/repos/%s/actions/runs/%d/artifacts?per_page=100&name=%s",
		c.baseURL, repo, run, url.QueryEscape(name)), &out); err != nil {
		return nil, err
	}
	return out.Artifacts, nil
}

// ArtifactZip streams artifact id's zip; the caller closes it. GitHub redirects to blob storage
// with a signed URL, so the Authorization header the redirect drops is not needed.
func (c *Client) ArtifactZip(ctx context.Context, repo string, id int64) (io.ReadCloser, error) {
	if repo == "" || id <= 0 {
		return nil, fmt.Errorf("ghclient: repo and an artifact id are required")
	}
	req, err := c.newGetRequest(ctx, c.baseURL+"/repos/"+repo+"/actions/artifacts/"+strconv.FormatInt(id, 10)+"/zip")
	if err != nil {
		return nil, err
	}
	return c.stream(req, artifactZipTimeout)
}

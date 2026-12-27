package ghclient

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestCheckRunsReadEveryFieldTheSnapshotsIngestNeeds(t *testing.T) {
	run := `{"check_runs":[{"id":1001,"name":"visual (web)","head_sha":"1d6d","status":"completed",
		"conclusion":"success","started_at":"2026-11-06T13:42:03Z","completed_at":"2026-11-06T13:57:10Z",
		"details_url":"https://github.com/o/r/actions/runs/2002/job/1001",
		"app":{"slug":"github-actions"},"check_suite":{"id":114416829908},"pull_requests":[{"number":3811}]}]}`
	c := fakeGitHub(t, map[string]string{
		"/repos/o/r/commits/1d6d/check-runs":              run,
		"/repos/o/r/check-suites/114416829908/check-runs": run,
	})
	for name, list := range map[string]func() ([]CheckRun, error){
		"commit": func() ([]CheckRun, error) { return c.CheckRuns(context.Background(), "o/r", "1d6d") },
		"suite":  func() ([]CheckRun, error) { return c.SuiteCheckRuns(context.Background(), "o/r", 114416829908) },
	} {
		runs, err := list()
		if err != nil || len(runs) != 1 {
			t.Fatalf("%s: %v %+v", name, err, runs)
		}
		r := runs[0]
		if r.ID != 1001 || r.App.Slug != "github-actions" || r.CheckSuite.ID != 114416829908 ||
			r.CompletedAt == nil || len(r.PullRequests) != 1 || r.PullRequests[0].Number != 3811 {
			t.Fatalf("%s: run = %+v", name, r)
		}
	}
}

func TestJobAndRunArtifacts(t *testing.T) {
	var query string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/o/r/actions/jobs/1001":
			_, _ = io.WriteString(w, `{"id":1001,"run_id":2002,"run_attempt":2,"head_sha":"1d6d"}`)
		case "/repos/o/r/actions/runs/2002/artifacts":
			query = r.URL.RawQuery
			_, _ = io.WriteString(w, `{"artifacts":[{"id":7,"name":"screenshots-web","size_in_bytes":120,
				"expired":false,"created_at":"2026-11-06T13:57:00Z","workflow_run":{"id":2002}}]}`)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	c := New("pat", srv.URL, nil)
	job, err := c.Job(context.Background(), "o/r", 1001)
	if err != nil || job.RunAttempt != 2 || job.RunID != 2002 {
		t.Fatalf("job = %+v, %v", job, err)
	}
	arts, err := c.RunArtifacts(context.Background(), "o/r", 2002, "screenshots-web")
	if err != nil || len(arts) != 1 || arts[0].ID != 7 || arts[0].CreatedAt.IsZero() || arts[0].WorkflowRun.ID != 2002 {
		t.Fatalf("artifacts = %+v, %v", arts, err)
	}
	if query != "per_page=100&name=screenshots-web" {
		t.Fatalf("query = %q", query)
	}
	if _, err := c.Job(context.Background(), "o/r", 1); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing job = %v", err)
	}
}

// The zip redirects to blob storage, which must not see the token.
func TestArtifactZipFollowsTheRedirectWithoutTheToken(t *testing.T) {
	blob := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "" {
			http.Error(w, "token leaked", http.StatusBadRequest)
			return
		}
		_, _ = io.WriteString(w, "PK zip bytes")
	}))
	t.Cleanup(blob.Close)
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/o/r/actions/artifacts/7/zip":
			http.Redirect(w, r, strings.Replace(blob.URL, "127.0.0.1", "localhost", 1)+"/blob", http.StatusFound)
		case "/repos/o/r/actions/artifacts/8/zip":
			http.Error(w, "expired", http.StatusGone)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(api.Close)
	c := New("pat", api.URL, nil)
	rc, err := c.ArtifactZip(context.Background(), "o/r", 7)
	if err != nil {
		t.Fatal(err)
	}
	defer rc.Close()
	if body, _ := io.ReadAll(rc); string(body) != "PK zip bytes" {
		t.Fatalf("body = %q", body)
	}
	if _, err := c.ArtifactZip(context.Background(), "o/r", 8); !errors.Is(err, ErrNotFound) {
		t.Fatalf("an expired artifact = %v, want ErrNotFound", err)
	}
}

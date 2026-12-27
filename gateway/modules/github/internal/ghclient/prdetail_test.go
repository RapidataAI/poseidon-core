package ghclient

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
)

func fakeGitHub(t *testing.T, routes map[string]string) *Client {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, ok := routes[r.URL.Path]
		if !ok {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)
	return New("pat", srv.URL, nil)
}

func TestGetPullRequestReadsBranchDiffSizeAndBody(t *testing.T) {
	c := fakeGitHub(t, map[string]string{
		"/repos/acme/widgets/pulls/412": `{"state":"open","draft":true,"title":"fix(widgets): raise cap",
			"html_url":"https://github.com/acme/widgets/pull/412","head":{"sha":"abc","ref":"fix(widgets)/raise-cap"},
			"additions":21,"deletions":1,"changed_files":2,"body":"## Why\nThe cap tops out at 1000.","merge_commit_sha":"test-merge"}`,
		"/repos/acme/widgets/pulls/1": `{"state":"closed","merged":true,"merge_commit_sha":"m1","head":{"sha":"h1"}}`,
	})
	pr, err := c.GetPullRequest(context.Background(), "acme/widgets", 412)
	if err != nil {
		t.Fatal(err)
	}
	if pr.HeadRef != "fix(widgets)/raise-cap" || pr.Additions != 21 || pr.Deletions != 1 || pr.ChangedFiles != 2 ||
		pr.Body != "## Why\nThe cap tops out at 1000." {
		t.Fatalf("pr = %+v", pr)
	}
	merged, err := c.GetPullRequest(context.Background(), "acme/widgets", 1)
	if err != nil || merged.State != "merged" || merged.MergeSHA != "m1" {
		t.Fatalf("merged = %+v, %v", merged, err)
	}
	if pr.MergeSHA != "" {
		t.Fatalf("an open PR's test merge is no merge commit: %+v", pr)
	}
}

func TestCIRollupKeepsEveryJob(t *testing.T) {
	c := fakeGitHub(t, map[string]string{
		"/repos/acme/widgets/commits/abc/check-runs": `{"check_runs":[
			{"name":"build","status":"completed","conclusion":"success","started_at":"2026-10-18T10:00:00Z","completed_at":"2026-10-18T10:01:12Z","html_url":"https://ci/build"},
			{"name":"e2e","status":"in_progress","started_at":"2026-10-18T10:00:00Z"}]}`,
		"/repos/acme/widgets/commits/abc/status": `{"state":"success","total_count":1,"statuses":[
			{"context":"argos","state":"success","target_url":"https://argos/1","created_at":"2026-10-18T10:00:00Z","updated_at":"2026-10-18T10:02:00Z"}]}`,
	})
	state, checks, err := c.CIRollup(context.Background(), "acme/widgets", "abc")
	if err != nil {
		t.Fatal(err)
	}
	if state != "pending" {
		t.Fatalf("state = %q, want pending while e2e runs", state)
	}
	if len(checks) != 3 || checks[0].Name != "build" || checks[0].FinishedAt == nil || checks[1].Status != "in_progress" {
		t.Fatalf("checks = %+v", checks)
	}
	if argos := checks[2]; argos.Name != "argos" || argos.Status != "completed" || argos.Conclusion != "success" || argos.URL != "https://argos/1" {
		t.Fatalf("a commit status reads as a finished check: %+v", argos)
	}
}

func TestListPullRequestFiles(t *testing.T) {
	c := fakeGitHub(t, map[string]string{
		"/repos/acme/widgets/pulls/412/files": `[
			{"filename":"widgets/config.go","status":"modified","additions":3,"deletions":1,"patch":"@@ -1 +1 @@"},
			{"filename":"widgets/new.go","previous_filename":"widgets/old.go","status":"renamed","additions":0,"deletions":0}]`,
	})
	files, err := c.ListPullRequestFiles(context.Background(), "acme/widgets", 412)
	if err != nil {
		t.Fatal(err)
	}
	if len(files) != 2 || files[0].Patch == "" || files[1].PreviousPath != "widgets/old.go" {
		t.Fatalf("files = %+v", files)
	}
}

func TestOpenPullRequests(t *testing.T) {
	c := fakeGitHub(t, map[string]string{
		"/repos/acme/widgets/pulls": `[{"number":3848,"title":"feat(widgets): add a widget","draft":true,
			"html_url":"https://github.com/acme/widgets/pull/3848","head":{"sha":"h1"}}]`,
	})
	prs, err := c.OpenPullRequests(context.Background(), "acme/widgets")
	if err != nil {
		t.Fatal(err)
	}
	if len(prs) != 1 || prs[0].Number != 3848 || !prs[0].Draft || prs[0].HeadSHA != "h1" {
		t.Fatalf("prs = %+v", prs)
	}
}

func TestContainsReadsTheCompareStatus(t *testing.T) {
	c := fakeGitHub(t, map[string]string{
		"/repos/acme/widgets/compare/m1...later":  `{"status":"ahead"}`,
		"/repos/acme/widgets/compare/m1...m1":     `{"status":"identical"}`,
		"/repos/acme/widgets/compare/m1...before": `{"status":"behind"}`,
		"/repos/acme/widgets/compare/m1...side":   `{"status":"diverged"}`,
	})
	for head, want := range map[string]bool{"later": true, "m1": true, "before": false, "side": false} {
		got, err := c.Contains(context.Background(), "acme/widgets", "m1", head)
		if err != nil || got != want {
			t.Errorf("Contains(m1, %s) = %v, %v; want %v", head, got, err, want)
		}
	}
}

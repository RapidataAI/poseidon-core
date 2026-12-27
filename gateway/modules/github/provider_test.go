package github

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/RapidataAI/poseidon-core/gateway/modules/github/internal/ghapp"
	"github.com/RapidataAI/poseidon-core/gateway/modules/github/internal/ghclient"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
	"github.com/RapidataAI/poseidon-core/pkg/vcsapi"
)

func testGHApp(t *testing.T, fn http.HandlerFunc) (*ghapp.App, *httptest.Server) {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	pemKey := pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)})
	srv := httptest.NewServer(fn)
	t.Cleanup(srv.Close)
	app, err := ghapp.New("7", pemKey, srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	app.HTTP = srv.Client()
	return app, srv
}

func TestAppOpsRepoWriterCIAndDeployments(t *testing.T) {
	ctx := context.Background()
	var sawDeleteEntry bool
	var deploymentTag, statusDescription string
	var mu sync.Mutex
	var mints []map[string]any
	app, srv := testGHApp(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/repos/o/r/installation":
			_ = json.NewEncoder(w).Encode(map[string]any{"id": 11, "account": map[string]any{"login": "o"}})
		case r.Method == http.MethodGet && r.URL.Path == "/app/installations":
			_ = json.NewEncoder(w).Encode([]map[string]any{{"id": 12, "account": map[string]any{"login": "sandbox"}}})
		case r.Method == http.MethodPost && strings.HasPrefix(r.URL.Path, "/app/installations/"):
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			mu.Lock()
			mints = append(mints, body)
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{"token": "ghs_app", "expires_at": time.Now().Add(time.Hour).UTC().Format(time.RFC3339)})
		case r.Method == http.MethodDelete && r.URL.Path == "/installation/token":
			w.WriteHeader(http.StatusNoContent)
		case r.Method == http.MethodGet && r.URL.Path == "/repos/o/r/git/commits/parent-sha":
			_ = json.NewEncoder(w).Encode(map[string]any{"tree": map[string]any{"sha": "base-tree"}})
		case r.Method == http.MethodPost && r.URL.Path == "/repos/o/r/git/trees":
			var body struct {
				Tree []map[string]any `json:"tree"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			for _, e := range body.Tree {
				if e["path"] == "old.txt" && e["sha"] == nil {
					sawDeleteEntry = true
				}
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"sha": "new-tree"})
		case r.Method == http.MethodPost && r.URL.Path == "/repos/o/r/git/commits":
			_ = json.NewEncoder(w).Encode(map[string]any{"sha": "new-commit"})
		case r.Method == http.MethodPatch && r.URL.Path == "/repos/o/r/git/refs/heads/main":
			http.Error(w, `{"message":"Update is not a fast forward"}`, http.StatusUnprocessableEntity)
		case r.Method == http.MethodPost && r.URL.Path == "/orgs/sandbox/repos":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"full_name": "sandbox/agent-demo", "html_url": "https://github.com/sandbox/agent-demo",
				"clone_url": "https://github.com/sandbox/agent-demo.git", "private": true,
			})
		case r.Method == http.MethodPut && r.URL.Path == "/repos/sandbox/agent-demo/collaborators/alice":
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]any{"id": 55})
		case r.Method == http.MethodPost && r.URL.Path == "/repos/o/r/actions/workflows/build.yml/dispatches":
			w.WriteHeader(http.StatusNoContent)
		case r.Method == http.MethodGet && r.URL.Path == "/repos/o/r/actions/workflows/build.yml/runs":
			_ = json.NewEncoder(w).Encode(map[string]any{"workflow_runs": []map[string]any{{
				"id": 99, "html_url": "https://github.com/o/r/actions/runs/99", "display_title": "build",
				"status": "completed", "conclusion": "success", "head_sha": "abc",
			}}})
		case r.Method == http.MethodGet && r.URL.Path == "/repos/o/r/actions/runs/99/jobs":
			_ = json.NewEncoder(w).Encode(map[string]any{"jobs": []map[string]any{{
				"id": 101, "name": "test", "status": "in_progress", "html_url": "https://github.com/o/r/job/101",
				"steps": []map[string]any{{"name": "go test", "status": "in_progress"}},
			}}})
		case r.Method == http.MethodGet && r.URL.Path == "/repos/o/r/actions/jobs/101/logs":
			_, _ = w.Write([]byte("line1\nline2\nline3"))
		case r.Method == http.MethodPost && r.URL.Path == "/repos/o/r/deployments":
			var body struct {
				Payload map[string]string `json:"payload"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			deploymentTag = body.Payload["tag"]
			_ = json.NewEncoder(w).Encode(map[string]any{"id": 77})
		case r.Method == http.MethodPost && r.URL.Path == "/repos/o/r/deployments/77/statuses":
			var body struct{ Description string }
			_ = json.NewDecoder(r.Body).Decode(&body)
			statusDescription = body.Description
			w.WriteHeader(http.StatusCreated)
		default:
			http.Error(w, "unexpected "+r.Method+" "+r.URL.Path, http.StatusNotFound)
		}
	})

	ops := newAppOps(app, nil, srv.URL)
	sha, err := ops.Commit(ctx, "o/r", "parent-sha", "update", []vcsapi.FileChange{
		{Path: "a.txt", Content: []byte("hello")},
		{Path: "old.txt", Delete: true},
	})
	if err != nil || sha != "new-commit" || !sawDeleteEntry {
		t.Fatalf("Commit = %q, %v, sawDelete=%v", sha, err, sawDeleteEntry)
	}
	if err := ops.UpdateRef(ctx, "o/r", "main", "new-commit"); !errors.Is(err, vcsapi.ErrConflict) {
		t.Fatalf("UpdateRef err = %v, want vcsapi.ErrConflict", err)
	}
	created, err := ops.CreateOrgRepo(ctx, "sandbox", "agent-demo", "desc", true)
	if err != nil || created.FullName != "sandbox/agent-demo" || !created.Private {
		t.Fatalf("CreateOrgRepo = %+v, %v", created, err)
	}
	invited, err := ops.AddCollaborator(ctx, "sandbox/agent-demo", "alice", "admin")
	if err != nil || !invited {
		t.Fatalf("AddCollaborator = %v, %v", invited, err)
	}
	if err := ops.DispatchPipeline(ctx, "o/r", "build.yml", "main", map[string]string{"sha": "abc"}); err != nil {
		t.Fatalf("DispatchPipeline: %v", err)
	}
	runs, err := ops.PipelineRuns(ctx, "o/r", "build.yml", time.Now().Add(-time.Hour))
	if err != nil || len(runs) != 1 || runs[0].ID != "99" || runs[0].NumericID != 99 {
		t.Fatalf("PipelineRuns = %+v, %v", runs, err)
	}
	jobs, err := ops.RunJobs(ctx, "o/r", 99)
	if err != nil || len(jobs) != 1 || jobs[0].CurrentStep != "go test" || jobs[0].ID != "101" {
		t.Fatalf("RunJobs = %+v, %v", jobs, err)
	}
	tail, err := ops.JobLogTail(ctx, "o/r", 101, 11)
	if err != nil || tail != "line2\nline3" {
		t.Fatalf("JobLogTail = %q, %v", tail, err)
	}
	depID, err := ops.CreateDeployment(ctx, "o/r", vcsapi.Deployment{Ref: "abc", Environment: "prod", Payload: map[string]string{"tag": "v1.2.3"}})
	if err != nil || depID != 77 || deploymentTag != "v1.2.3" {
		t.Fatalf("CreateDeployment = %d, %v, payload tag %q", depID, err, deploymentTag)
	}
	if err := ops.SetDeploymentStatus(ctx, "o/r", depID, vcsapi.DeploymentStatus{
		State: "failure", Description: "build_failed: 🏗️ Build (once) › " + strings.Repeat("é", 200),
	}); err != nil {
		t.Fatalf("SetDeploymentStatus: %v", err)
	}
	if want := "build_failed: \uFE0F Build (once) › " + strings.Repeat("é", 109); statusDescription != want {
		t.Fatalf("status description = %q, want %q", statusDescription, want)
	}

	// Every repo-level mint is scoped to its single repository and minimal permissions.
	mu.Lock()
	defer mu.Unlock()
	if len(mints) != 6 {
		t.Fatalf("mint count = %d, want 6 (contents:write, admin:write, admin:write+repo, actions:write, actions:read, deployments:write): %v", len(mints), mints)
	}
	wantScopes := []struct {
		repos []any
		perm  string
		level string
	}{
		{[]any{"r"}, "contents", "write"},
		{nil, "administration", "write"},
		{[]any{"agent-demo"}, "administration", "write"},
		{[]any{"r"}, "actions", "write"},
		{[]any{"r"}, "actions", "read"},
		{[]any{"r"}, "deployments", "write"},
	}
	for i, want := range wantScopes {
		got := mints[i]
		if len(want.repos) == 0 {
			if got["repositories"] != nil {
				t.Errorf("mint[%d] repositories = %#v, want nil", i, got["repositories"])
			}
		} else if !reflect.DeepEqual(got["repositories"], want.repos) {
			t.Errorf("mint[%d] repositories = %#v, want %#v", i, got["repositories"], want.repos)
		}
		perms, _ := got["permissions"].(map[string]any)
		if perms[want.perm] != want.level {
			t.Errorf("mint[%d] permissions = %v, want %s:%s", i, perms, want.perm, want.level)
		}
	}
}

func TestAppOpsRejectsInvalidRepos(t *testing.T) {
	ctx := context.Background()
	app, srv := testGHApp(t, func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("unexpected upstream call for invalid repo: %s %s", r.Method, r.URL.Path)
		http.Error(w, "should not be called", http.StatusInternalServerError)
	})
	ops := newAppOps(app, nil, srv.URL)
	for _, bad := range []string{"", "noslash", "a/b/c", "../etc/passwd", "o/..", "o/r?x=1", "o/r#frag", "o/a..b"} {
		if _, err := ops.Commit(ctx, bad, "sha", "msg", nil); !errors.Is(err, moduleapi.ErrInvalidPRRepo) {
			t.Errorf("Commit(%q) err = %v, want ErrInvalidPRRepo", bad, err)
		}
		if err := ops.DispatchPipeline(ctx, bad, "ci.yml", "main", nil); !errors.Is(err, moduleapi.ErrInvalidPRRepo) {
			t.Errorf("DispatchPipeline(%q) err = %v, want ErrInvalidPRRepo", bad, err)
		}
		if _, err := ops.AddCollaborator(ctx, bad, "alice", "admin"); !errors.Is(err, moduleapi.ErrInvalidPRRepo) {
			t.Errorf("AddCollaborator(%q) err = %v, want ErrInvalidPRRepo", bad, err)
		}
	}
}

func TestProviderMetadataAndErrors(t *testing.T) {
	p := &provider{host: "github.com", defaultNamespace: "acme"}
	info := p.Info()
	if !slices.Equal(info.ImageHosts, []string{"github.com", "githubusercontent.com"}) {
		t.Fatalf("ImageHosts = %v", info.ImageHosts)
	}
	ghes := &provider{host: "github.corp.internal", defaultNamespace: "acme"}
	if got := ghes.Info().ImageHosts; !slices.Equal(got, []string{"github.corp.internal"}) {
		t.Fatalf("GHES ImageHosts = %v, want [github.corp.internal]", got)
	}
	wInfo := workloadTokenAdapter{p: p}.Info()
	if wInfo.ID != ID || wInfo.Host != "github.com" || wInfo.NotConnectedCode != "github_not_connected" {
		t.Fatalf("WorkloadTokenSource.Info() = %+v", wInfo)
	}
	if _, err := p.OpenPullRequest(context.Background(), moduleapi.PRCredential{Token: "t"}, "group/sub/repo", moduleapi.NewPullRequest{}); !errors.Is(err, moduleapi.ErrInvalidPRRepo) {
		t.Fatalf("OpenPullRequest subgroup err = %v, want moduleapi.ErrInvalidPRRepo", err)
	}
	comments := convertComments([]ghclient.Comment{
		{ID: 10, ReviewID: 42, Inline: true},
		{ID: 11, ReviewID: 0},
	})
	if comments[0].ReviewRef != "42" || comments[1].ReviewRef != "" {
		t.Fatalf("ReviewRef = [%q, %q], want [\"42\", \"\"]", comments[0].ReviewRef, comments[1].ReviewRef)
	}
}

func TestReaderErrorTranslation(t *testing.T) {
	for status, want := range map[int]error{
		http.StatusUnauthorized:        vcsapi.ErrUnauthorized,
		http.StatusForbidden:           vcsapi.ErrForbidden,
		http.StatusNotFound:            vcsapi.ErrNotFound,
		http.StatusUnprocessableEntity: vcsapi.ErrConflict,
	} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			http.Error(w, `{"message":"err"}`, status)
		}))
		t.Cleanup(srv.Close)
		r := &readerAdapter{cl: ghclient.New("tok", srv.URL, srv.Client())}
		_, err := r.GetPullRequest(context.Background(), "o/r", 1)
		if !errors.Is(err, want) {
			t.Errorf("HTTP %d -> err = %v, want %v", status, err, want)
		}
	}
}

func TestReaderResolveImageURL(t *testing.T) {
	const (
		uid = "0f0e1d2c-3b4a-5968-7766-554433221100"
		sha = "0123456789abcdef0123456789abcdef01234567"
	)
	cases := []struct {
		name     string
		host     string
		repo     string
		rawURL   string
		wantURL  string
		wantOkay bool
	}{
		{
			name: "github.com user-attachments", host: "github.com", repo: "acme/widgets",
			rawURL:  "https://github.com/user-attachments/assets/" + strings.ToUpper(uid),
			wantURL: "https://github.com/user-attachments/assets/" + uid, wantOkay: true,
		},
		{
			name: "github.com repo assets case-insensitive owner", host: "github.com", repo: "acme/widgets",
			rawURL:  "https://github.com/Acme/widgets/assets/123/" + uid,
			wantURL: "https://github.com/user-attachments/assets/" + uid, wantOkay: true,
		},
		{
			name: "github.com blob to raw", host: "github.com", repo: "acme/widgets",
			rawURL:  "https://github.com/acme/widgets/blob/main/docs/a.png?raw=true",
			wantURL: "https://raw.githubusercontent.com/acme/widgets/main/docs/a.png", wantOkay: true,
		},
		{
			name: "github.com raw with percent-encoded path", host: "github.com", repo: "acme/widgets",
			rawURL:  "https://github.com/acme/widgets/raw/feat(x)/y/a%20b.png",
			wantURL: "https://raw.githubusercontent.com/acme/widgets/feat(x)/y/a%20b.png", wantOkay: true,
		},
		{
			name: "raw.githubusercontent.com strips query", host: "github.com", repo: "acme/widgets",
			rawURL:  "https://raw.githubusercontent.com/acme/widgets/" + sha + "/a.png?token=x",
			wantURL: "https://raw.githubusercontent.com/acme/widgets/" + sha + "/a.png", wantOkay: true,
		},
		{
			name: "private-user-images.githubusercontent.com rewrites to attachments", host: "github.com", repo: "acme/widgets",
			rawURL:  "https://private-user-images.githubusercontent.com/123/45-" + uid + ".png?jwt=eyJ",
			wantURL: "https://github.com/user-attachments/assets/" + uid, wantOkay: true,
		},
		{
			name: "default empty host uses github.com", host: "", repo: "acme/widgets",
			rawURL:  "https://github.com/acme/widgets/blob/main/a.png",
			wantURL: "https://raw.githubusercontent.com/acme/widgets/main/a.png", wantOkay: true,
		},
		{
			name: "GHES blob rewrites to GHES raw", host: "github.corp.internal", repo: "acme/widgets",
			rawURL:  "https://github.corp.internal/acme/widgets/blob/main/docs/a.png?raw=true",
			wantURL: "https://github.corp.internal/acme/widgets/raw/main/docs/a.png", wantOkay: true,
		},
		{
			name: "GHES user-attachments", host: "github.corp.internal", repo: "acme/widgets",
			rawURL:  "https://github.corp.internal/user-attachments/assets/" + strings.ToUpper(uid),
			wantURL: "https://github.corp.internal/user-attachments/assets/" + uid, wantOkay: true,
		},
		{
			name: "GHES repo assets", host: "github.corp.internal", repo: "acme/widgets",
			rawURL:  "https://github.corp.internal/Acme/widgets/assets/9/" + uid,
			wantURL: "https://github.corp.internal/user-attachments/assets/" + uid, wantOkay: true,
		},
		{
			name: "GHES raw subdomain", host: "github.corp.internal", repo: "acme/widgets",
			rawURL:  "https://raw.github.corp.internal/acme/widgets/main/a.png?token=abc",
			wantURL: "https://raw.github.corp.internal/acme/widgets/main/a.png", wantOkay: true,
		},
		// SSRF and validation rejections.
		{name: "foreign host on github.com", host: "github.com", repo: "acme/widgets", rawURL: "https://evil.example/acme/widgets/blob/main/a.png"},
		{name: "GHES host rejected on github.com adapter", host: "github.com", repo: "acme/widgets", rawURL: "https://github.corp.internal/acme/widgets/blob/main/a.png"},
		{name: "public github.com rejected on GHES adapter", host: "github.corp.internal", repo: "acme/widgets", rawURL: "https://github.com/acme/widgets/blob/main/a.png"},
		{name: "wrong owner on github.com", host: "github.com", repo: "acme/widgets", rawURL: "https://github.com/other-org/secret/blob/main/a.png"},
		{name: "wrong owner on raw.githubusercontent.com", host: "github.com", repo: "acme/widgets", rawURL: "https://raw.githubusercontent.com/other-org/secret/main/a.png"},
		{name: "wrong owner on GHES", host: "github.corp.internal", repo: "acme/widgets", rawURL: "https://github.corp.internal/other-org/secret/blob/main/a.png"},
		{name: "dotdot traversal raw", host: "github.com", repo: "acme/widgets", rawURL: "https://raw.githubusercontent.com/acme/widgets/main/../../other/secret/main/a.png"},
		{name: "percent-encoded dotdot traversal", host: "github.com", repo: "acme/widgets", rawURL: "https://raw.githubusercontent.com/acme/widgets/main/%2e%2e/%2e%2e/other/a.png"},
		{name: "encoded slash traversal", host: "github.com", repo: "acme/widgets", rawURL: "https://github.com/acme/widgets/blob/main/..%2F..%2Fx/a.png"},
		{name: "GHES dotdot traversal", host: "github.corp.internal", repo: "acme/widgets", rawURL: "https://github.corp.internal/acme/widgets/blob/main/../../other/a.png"},
		{name: "empty path segment", host: "github.com", repo: "acme/widgets", rawURL: "https://github.com/acme/widgets/blob/main//a.png"},
		{name: "plain http rejected", host: "github.com", repo: "acme/widgets", rawURL: "http://github.com/user-attachments/assets/" + uid},
		{name: "custom port rejected", host: "github.com", repo: "acme/widgets", rawURL: "https://github.com:444/user-attachments/assets/" + uid},
		{name: "userinfo rejected", host: "github.com", repo: "acme/widgets", rawURL: "https://u:p@github.com/user-attachments/assets/" + uid},
		{name: "non-image pull path", host: "github.com", repo: "acme/widgets", rawURL: "https://github.com/acme/widgets/pull/3"},
		{name: "public user-images rejected", host: "github.com", repo: "acme/widgets", rawURL: "https://user-images.githubusercontent.com/1/a.png"},
		{name: "invalid repo", host: "github.com", repo: "not-a-repo", rawURL: "https://github.com/user-attachments/assets/" + uid},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := &readerAdapter{host: tc.host}
			got, ok := r.ResolveImageURL(tc.rawURL, tc.repo)
			if got != tc.wantURL || ok != tc.wantOkay {
				t.Fatalf("ResolveImageURL(%q, %q) = (%q, %v), want (%q, %v)", tc.rawURL, tc.repo, got, ok, tc.wantURL, tc.wantOkay)
			}
		})
	}
}

package ghclient

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/go-git/go-billy/v5/memfs"
	git "github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/config"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/object"
	gitclient "github.com/go-git/go-git/v5/plumbing/transport/client"
	"github.com/go-git/go-git/v5/plumbing/transport/server"
	"github.com/go-git/go-git/v5/storage/memory"
)

func TestRepositoryFetchAndNonForcePush(t *testing.T) {
	remoteStore := memory.NewStorage()
	fs := memfs.New()
	remote, err := git.Init(remoteStore, fs)
	if err != nil {
		t.Fatal(err)
	}
	file, err := fs.Create("main.tex")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = file.Write([]byte("work"))
	_ = file.Close()
	wt, err := remote.Worktree()
	if err != nil {
		t.Fatal(err)
	}
	if _, err = wt.Add("main.tex"); err != nil {
		t.Fatal(err)
	}
	base, err := wt.Commit("initial", &git.CommitOptions{Author: &object.Signature{Name: "Ada", Email: "ada@example.com", When: time.Now()}})
	if err != nil {
		t.Fatal(err)
	}
	if err = remoteStore.SetReference(plumbing.NewHashReference("refs/heads/main", base)); err != nil {
		t.Fatal(err)
	}
	previous := gitclient.Protocols["https"]
	gitclient.InstallProtocol("https", server.NewServer(server.MapLoader{"https://github.com/o/r.git": remoteStore}))
	t.Cleanup(func() { gitclient.InstallProtocol("https", previous) })
	local, err := git.Init(memory.NewStorage(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = local.CreateRemote(&config.RemoteConfig{Name: "origin", URLs: []string{"https://github.com/unused/unused.git"}}); err != nil {
		t.Fatal(err)
	}
	c := New("token", "", nil)
	if err = c.FetchRepository(context.Background(), local, "o/r", "main", "refs/remotes/origin/work"); err != nil {
		t.Fatal(err)
	}
	ref, err := local.Reference("refs/remotes/origin/work", true)
	if err != nil || ref.Hash() != base {
		t.Fatalf("fetch %v %v", ref, err)
	}
	parent, err := local.CommitObject(base)
	if err != nil {
		t.Fatal(err)
	}
	child := *parent
	child.Message = "local changes"
	child.ParentHashes = []plumbing.Hash{base}
	raw := local.Storer.NewEncodedObject()
	if err = child.Encode(raw); err != nil {
		t.Fatal(err)
	}
	head, err := local.Storer.SetEncodedObject(raw)
	if err != nil {
		t.Fatal(err)
	}
	if err = local.Storer.SetReference(plumbing.NewHashReference("refs/heads/work", head)); err != nil {
		t.Fatal(err)
	}
	if err = c.PushRepository(t.Context(), local, "o/r", "refs/heads/work", "docs(work)/edits"); err != nil {
		t.Fatal(err)
	}
	pushed, err := remote.Reference("refs/heads/docs(work)/edits", true)
	if err != nil || pushed.Hash() != head {
		t.Fatalf("push %v %v", pushed, err)
	}
	main, err := remote.Reference("refs/heads/main", true)
	if err != nil || main.Hash() != base {
		t.Fatal("base branch changed")
	}
	if err = local.Storer.SetReference(plumbing.NewHashReference("refs/heads/work", base)); err != nil {
		t.Fatal(err)
	}
	if err = c.PushRepository(t.Context(), local, "o/r", "refs/heads/work", "docs(work)/edits"); err == nil {
		t.Fatal("non-fast-forward push was accepted")
	}
}
func TestGitRemoteValidation(t *testing.T) {
	for _, tc := range []struct{ repo, branch string }{{"https://evil.test/o/r", "main"}, {"o/r", "../main"}, {"o/r", "main:other"}, {"o/r", ""}} {
		if _, err := gitRemote(tc.repo, tc.branch); err == nil {
			t.Fatalf("accepted %+v", tc)
		}
	}
	for _, ref := range []string{"", "+refs/heads/work", "work", "refs/heads/*", "refs/heads/a:b"} {
		if err := checkLocalRef(ref); err == nil {
			t.Fatalf("accepted local ref %q", ref)
		}
	}
}
func TestFindOpenPullRequestUsesExactHead(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("head") != "o:docs(work)/edits" || r.URL.Query().Get("state") != "open" {
			t.Errorf("query %s", r.URL)
		}
		_ = json.NewEncoder(w).Encode([]CreatedPullRequest{{Number: 7, URL: "https://github.com/o/r/pull/7", Draft: true}})
	}))
	defer srv.Close()
	pr, err := New("token", srv.URL, nil).FindOpenPullRequest(t.Context(), "o/r", "docs(work)/edits")
	if err != nil || pr.Number != 7 {
		t.Fatalf("%+v %v", pr, err)
	}
}

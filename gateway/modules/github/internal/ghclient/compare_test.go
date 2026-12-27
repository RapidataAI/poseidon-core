package ghclient

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestCompareAndCommitSHA(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/o/r/compare/a...main":
			_, _ = fmt.Fprintf(w, `{"status":"ahead","ahead_by":3,"behind_by":0,"files":[{"patch":"%s"}]}`,
				strings.Repeat("x", 2<<20))
		case "/repos/o/r/commits/v1.0.0":
			if r.Header.Get("Accept") != "application/vnd.github.sha" {
				http.Error(w, "accept", http.StatusBadRequest)
				return
			}
			_, _ = w.Write([]byte("d0446de46ef20ede02a22a0a371783e3a2af73bf"))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	c := New("tok", srv.URL, srv.Client())
	cmp, err := c.Compare(context.Background(), "o/r", "a", "main")
	if err != nil || cmp != (Comparison{Status: "ahead", AheadBy: 3}) {
		t.Fatalf("Compare = %+v, %v", cmp, err)
	}
	sha, err := c.CommitSHA(context.Background(), "o/r", "v1.0.0")
	if err != nil || sha != "d0446de46ef20ede02a22a0a371783e3a2af73bf" {
		t.Fatalf("CommitSHA = %q, %v", sha, err)
	}
	if _, err := c.CommitSHA(context.Background(), "o/r", "nope"); err == nil {
		t.Fatal("a missing ref must be an error")
	}
}

func TestTagsPeelsAnnotatedTags(t *testing.T) {
	s := &graphQLServer{reply: func(w http.ResponseWriter, call graphQLCall, _ int) {
		if call.Variables["owner"] != "o" || call.Variables["name"] != "r" || call.Variables["n"] != float64(100) {
			t.Errorf("variables = %v", call.Variables)
		}
		_, _ = w.Write([]byte(`{"data":{"repository":{"refs":{"nodes":[` +
			`{"name":"v2","target":{"oid":"tagobj","target":{"oid":"c2"}}},` +
			`{"name":"v1","target":{"oid":"c1"}}]}}}}`))
	}}
	tags, err := newGraphQLClient(t, s).Tags(context.Background(), "o/r", 500)
	if err != nil || len(tags) != 2 || tags[0] != (Tag{Name: "v2", SHA: "c2"}) || tags[1] != (Tag{Name: "v1", SHA: "c1"}) {
		t.Fatalf("Tags = %+v, %v", tags, err)
	}
	if _, err := newGraphQLClient(t, s).Tags(context.Background(), "nope", 1); err == nil {
		t.Fatal("a repo without an owner must be an error")
	}
}

func TestCompareCommitsReadsPagesUpToTheCap(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/repos/o/r/compare/a...b" {
			http.NotFound(w, r)
			return
		}
		commits := make([]string, 0, 100)
		for i := range 100 {
			commits = append(commits, fmt.Sprintf(`{"sha":"p%s-%d","commit":{"message":"m"},"author":{"login":"ada"}}`,
				r.URL.Query().Get("page"), i))
		}
		patch := strings.Repeat("+x\\n", 1<<20) // a range's file patches easily pass 1 MB
		_, _ = fmt.Fprintf(w, `{"status":"ahead","total_commits":250,"commits":[%s],"files":[{"patch":"%s"}]}`,
			strings.Join(commits, ","), patch)
	}))
	defer srv.Close()
	c := New("tok", srv.URL, srv.Client())
	cr, err := c.CompareCommits(context.Background(), "o/r", "a", "b", 2)
	if err != nil || cr.Total != 250 || len(cr.Commits) != 200 || cr.Commits[100].SHA != "p2-0" || cr.Commits[0].Author != "ada" {
		t.Fatalf("CompareCommits = %d/%d %+v, %v", len(cr.Commits), cr.Total, cr.Commits[:1], err)
	}
}

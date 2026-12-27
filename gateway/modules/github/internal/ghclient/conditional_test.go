package ghclient

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
)

// A repeat read of an unchanged file must go out as a conditional request and be
// answered from the memo. GitHub doesn't bill a 304 against the hourly budget, so
// this is what makes polling an unchanged repository free.
func TestFileContentReusesETagOn304(t *testing.T) {
	var requests, conditional int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		if r.Header.Get("If-None-Match") == `W/"abc123"` {
			conditional++
			w.WriteHeader(http.StatusNotModified)
			return
		}
		w.Header().Set("ETag", `W/"abc123"`)
		_, _ = w.Write([]byte(`{"job_id":"job_1"}`))
	}))
	defer srv.Close()

	c := New("t0ken", srv.URL, srv.Client())
	first, err := c.FileContent(t.Context(), "example-org/ab", "main", "experiments/x/result.json")
	if err != nil {
		t.Fatalf("first read: %v", err)
	}
	second, err := c.FileContent(t.Context(), "example-org/ab", "main", "experiments/x/result.json")
	if err != nil {
		t.Fatalf("second read: %v", err)
	}
	if string(first) != string(second) {
		t.Fatalf("bodies differ: %q vs %q", first, second)
	}
	if requests != 2 {
		t.Fatalf("requests: want 2, got %d", requests)
	}
	if conditional != 1 {
		t.Fatalf("conditional requests: want 1, got %d", conditional)
	}
}

// A 304 the client can't satisfy from the memo must be an error, never an empty
// body dressed up as the file — that would silently blank a record.
func TestConditionalRequest304WithoutMemoIsAnError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNotModified)
	}))
	defer srv.Close()

	c := New("t0ken", srv.URL, srv.Client())
	if _, err := c.FileContent(t.Context(), "example-org/ab", "main", "a.json"); err == nil {
		t.Fatal("want an error for an unsatisfiable 304, got nil")
	}
}

// A 404 must clear any memo entry: the file was deleted, and answering a later
// read from the stale body would resurrect it.
func TestConditionalRequestForgetsOn404(t *testing.T) {
	present := true
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if !present {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.Header().Set("ETag", `W/"v1"`)
		_, _ = w.Write([]byte("body"))
	}))
	defer srv.Close()

	c := New("t0ken", srv.URL, srv.Client())
	if _, err := c.FileContent(t.Context(), "example-org/ab", "main", "a.json"); err != nil {
		t.Fatalf("first read: %v", err)
	}
	present = false
	_, err := c.FileContent(t.Context(), "example-org/ab", "main", "a.json")
	if !errors.Is(err, ErrNotFound) {
		t.Fatalf("want ErrNotFound after deletion, got %v", err)
	}
	if _, ok := c.cachedCond(srv.URL + "/repos/example-org/ab/contents/a.json?ref=main"); ok {
		t.Fatal("memo entry survived a 404")
	}
}

// The tree listing rides the same conditional path. A truncated tree must still report
// ErrTreeTruncated from the memo, or callers would treat absence as proof a file doesn't exist.
func TestTreeReusesETagOn304(t *testing.T) {
	for _, truncated := range []bool{false, true} {
		var conditional int
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("If-None-Match") == `W/"tree1"` {
				conditional++
				w.WriteHeader(http.StatusNotModified)
				return
			}
			w.Header().Set("ETag", `W/"tree1"`)
			_, _ = fmt.Fprintf(w, `{"truncated":%v,"tree":[{"path":"experiments/a/result.json","type":"blob","sha":"b1"}]}`, truncated)
		}))
		c := New("t0ken", srv.URL, srv.Client())
		for range 2 {
			entries, err := c.Tree(t.Context(), "example-org/ab", "main")
			if truncated {
				if !errors.Is(err, ErrTreeTruncated) {
					t.Fatalf("want ErrTreeTruncated, got %v", err)
				}
				continue
			}
			if err != nil || len(entries) != 1 || entries[0].Path != "experiments/a/result.json" || entries[0].SHA != "b1" {
				t.Fatalf("Tree = %+v, %v", entries, err)
			}
		}
		srv.Close()
		if conditional != 1 {
			t.Fatalf("truncated=%v: conditional tree requests: want 1, got %d", truncated, conditional)
		}
	}
}

// Re-checking an unchanged PR and its CI is the Inbox's and the stale-CI sweep's steady state; every
// repeat must go out conditionally and be answered from the memo.
func TestPullRequestAndCIReuseETagOn304(t *testing.T) {
	bodies := map[string]string{
		"/repos/example-org/ab/pulls/7":                `{"state":"open","draft":true,"head":{"sha":"abc"}}`,
		"/repos/example-org/ab/commits/abc/check-runs": `{"check_runs":[{"name":"build","status":"completed","conclusion":"success"}]}`,
		"/repos/example-org/ab/commits/abc/status":     `{"statuses":[]}`,
	}
	conditional := map[string]int{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		etag := `W/"` + r.URL.Path + `"`
		if r.Header.Get("If-None-Match") == etag {
			conditional[r.URL.Path]++
			w.WriteHeader(http.StatusNotModified)
			return
		}
		w.Header().Set("ETag", etag)
		_, _ = w.Write([]byte(bodies[r.URL.Path]))
	}))
	defer srv.Close()

	c := New("t0ken", srv.URL, srv.Client())
	for i := range 2 {
		pr, err := c.GetPullRequest(t.Context(), "example-org/ab", 7)
		if err != nil || pr.State != "open" || !pr.Draft || pr.HeadSHA != "abc" {
			t.Fatalf("read %d: GetPullRequest = %+v, %v", i, pr, err)
		}
		state, checks, err := c.CIRollup(t.Context(), "example-org/ab", "abc")
		if err != nil || state != "success" || len(checks) != 1 {
			t.Fatalf("read %d: CIRollup = %q %+v, %v", i, state, checks, err)
		}
	}
	for path := range bodies {
		if conditional[path] != 1 {
			t.Errorf("%s answered from the memo %d times, want 1", path, conditional[path])
		}
	}
}

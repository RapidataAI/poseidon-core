package ghclient

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestCommitFilesBuildsOnBaseAndCreatesTheBranch(t *testing.T) {
	if got := BlobSHA([]byte("hello")); got != "b6fc4c620b67d95f953a5c1c1230aaab5db5a1b0" { // git hash-object
		t.Fatalf("BlobSHA = %s", got)
	}
	same := []byte("unchanged \x89PNG")
	var calls []string
	var tree map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls = append(calls, r.Method+" "+strings.TrimPrefix(r.URL.Path, "/repos/o/r"))
		switch {
		case r.URL.Path == "/repos/o/r/commits/main":
			_, _ = w.Write([]byte("base"))
		case r.URL.Path == "/repos/o/r/git/commits/base":
			_, _ = w.Write([]byte(`{"tree":{"sha":"t0"}}`))
		case r.URL.Path == "/repos/o/r/git/trees/t0":
			_, _ = w.Write([]byte(`{"tree":[{"path":"docs/fig.pdf","type":"blob","sha":"` + BlobSHA(same) + `"}]}`))
		case r.URL.Path == "/repos/o/r/git/blobs":
			_, _ = w.Write([]byte(`{"sha":"b1"}`))
		case r.URL.Path == "/repos/o/r/git/trees":
			_ = json.NewDecoder(r.Body).Decode(&tree)
			_, _ = w.Write([]byte(`{"sha":"t1"}`))
		case r.URL.Path == "/repos/o/r/git/commits":
			_, _ = w.Write([]byte(`{"sha":"c1"}`))
		case r.Method == http.MethodPatch:
			w.WriteHeader(http.StatusUnprocessableEntity)
		default:
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{}`))
		}
	}))
	defer srv.Close()
	sha, err := New("tok", srv.URL, nil).CommitFiles(context.Background(), "o/r", FileCommit{
		Base: "main", Branch: "docs/x", Message: "m",
		Files: map[string][]byte{"docs/main.tex": []byte("x"), "docs/fig.pdf": same}, Deletes: []string{"docs/old.tex"},
	})
	if err != nil || sha != "c1" {
		t.Fatalf("CommitFiles = %q, %v (calls %v)", sha, err, calls)
	}
	if tree["base_tree"] != "t0" || len(tree["tree"].([]any)) != 2 {
		t.Fatalf("tree = %v", tree)
	}
	if strings.Count(strings.Join(calls, ","), "POST /git/blobs") != 1 {
		t.Fatalf("a file the base holds was uploaded again: %v", calls)
	}
	if last := calls[len(calls)-1]; last != "POST /git/refs" {
		t.Fatalf("calls = %v", calls)
	}
}

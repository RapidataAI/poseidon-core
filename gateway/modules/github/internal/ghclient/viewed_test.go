package ghclient

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

type graphQLCall struct {
	Query     string         `json:"query"`
	Variables map[string]any `json:"variables"`
}

// graphQLServer answers POST /api/graphql with reply and records every call; any other path 404s.
type graphQLServer struct {
	t     *testing.T
	reply func(w http.ResponseWriter, call graphQLCall, n int)
	rest  map[string]string

	mu    sync.Mutex
	calls []graphQLCall
	paths []string
}

func (s *graphQLServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if got := r.Header.Get("Authorization"); got != "Bearer tok" {
		s.t.Errorf("Authorization = %q, want the client's token", got)
	}
	s.mu.Lock()
	s.paths = append(s.paths, r.Method+" "+r.URL.Path)
	s.mu.Unlock()
	if body, ok := s.rest[r.Method+" "+r.URL.Path]; ok {
		_, _ = w.Write([]byte(body))
		return
	}
	if r.Method != http.MethodPost || r.URL.Path != "/api/graphql" {
		http.NotFound(w, r)
		return
	}
	var call graphQLCall
	if err := json.NewDecoder(r.Body).Decode(&call); err != nil {
		s.t.Fatalf("decode graphql body: %v", err)
	}
	s.mu.Lock()
	s.calls = append(s.calls, call)
	n := len(s.calls)
	s.mu.Unlock()
	s.reply(w, call, n)
}

func newGraphQLClient(t *testing.T, s *graphQLServer) *Client {
	t.Helper()
	s.t = t
	srv := httptest.NewServer(s)
	t.Cleanup(srv.Close)
	return New("tok", srv.URL, srv.Client())
}

func filesPage(id, head string, next bool, cursor string, nodes ...string) string {
	ns := make([]string, 0, len(nodes))
	for _, n := range nodes {
		path, state, _ := strings.Cut(n, "=")
		ns = append(ns, fmt.Sprintf(`{"path":%q,"viewerViewedState":%q}`, path, state))
	}
	return fmt.Sprintf(`{"data":{"repository":{"pullRequest":{"id":%q,"headRefOid":%q,"files":{`+
		`"pageInfo":{"hasNextPage":%t,"endCursor":%q},"nodes":[%s]}}}}}`, id, head, next, cursor, strings.Join(ns, ","))
}

func TestViewedFilesPaginatesAndMapsStates(t *testing.T) {
	s := &graphQLServer{reply: func(w http.ResponseWriter, call graphQLCall, n int) {
		if call.Variables["owner"] != "acme" || call.Variables["name"] != "widgets" || call.Variables["number"] != float64(412) {
			t.Errorf("variables %v, want acme/widgets#412", call.Variables)
		}
		switch n {
		case 1:
			if call.Variables["after"] != nil {
				t.Errorf("first page after = %v, want null", call.Variables["after"])
			}
			_, _ = w.Write([]byte(filesPage("PR_1", "abc", true, "c1", "a.go=VIEWED", "b.ts=DISMISSED")))
		default:
			if call.Variables["after"] != "c1" {
				t.Errorf("second page after = %v, want c1", call.Variables["after"])
			}
			_, _ = w.Write([]byte(filesPage("PR_1", "abc", false, "c2", "c.md=UNVIEWED")))
		}
	}}
	c := newGraphQLClient(t, s)

	got, err := c.ViewedFiles(context.Background(), "acme/widgets", 412)
	if err != nil {
		t.Fatal(err)
	}
	want := PullRequestViewed{HeadSHA: "abc", Files: []ViewedFile{
		{"a.go", FileViewed}, {"b.ts", FileDismissed}, {"c.md", FileUnviewed},
	}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("ViewedFiles = %+v, want %+v", got, want)
	}
	if id, ok := c.nodeIDs.get(prKey("acme/widgets", 412)); !ok || id != "PR_1" {
		t.Fatalf("node id memo = %q %v, want PR_1", id, ok)
	}
}

func TestViewedFilesCapsPages(t *testing.T) {
	s := &graphQLServer{reply: func(w http.ResponseWriter, _ graphQLCall, n int) {
		_, _ = w.Write([]byte(filesPage("PR_1", "abc", true, "c"+strconv.Itoa(n), "f"+strconv.Itoa(n)+"=UNVIEWED")))
	}}
	c := newGraphQLClient(t, s)

	got, err := c.ViewedFiles(context.Background(), "acme/widgets", 1)
	if err != nil {
		t.Fatal(err)
	}
	if !got.Truncated || len(got.Files) != maxFilePages || len(s.calls) != maxFilePages {
		t.Fatalf("truncated %v with %d files after %d calls, want true/%d/%d",
			got.Truncated, len(got.Files), len(s.calls), maxFilePages, maxFilePages)
	}
}

func TestViewedFilesErrors(t *testing.T) {
	for name, tc := range map[string]struct {
		status int
		body   string
		want   error
	}{
		"not found":       {200, `{"data":{"repository":{"pullRequest":null}},"errors":[{"type":"NOT_FOUND","path":["repository","pullRequest"],"message":"Could not resolve"}]}`, ErrNotFound},
		"forbidden":       {200, `{"data":null,"errors":[{"type":"FORBIDDEN","message":"Resource not accessible by integration"}]}`, ErrForbidden},
		"bad token":       {401, `{"message":"Bad credentials"}`, ErrUnauthorized},
		"no pull request": {200, `{"data":{"repository":null}}`, ErrNotFound},
	} {
		t.Run(name, func(t *testing.T) {
			s := &graphQLServer{reply: func(w http.ResponseWriter, _ graphQLCall, _ int) {
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			}}
			_, err := newGraphQLClient(t, s).ViewedFiles(context.Background(), "acme/widgets", 1)
			if !errors.Is(err, tc.want) {
				t.Fatalf("err = %v, want %v", err, tc.want)
			}
		})
	}
}

// RATE_LIMITED arrives under HTTP 200, so the client pauses itself until the reset it names.
func TestViewedFilesRateLimitedPausesTheClient(t *testing.T) {
	reset := time.Now().Add(time.Minute).Unix()
	s := &graphQLServer{reply: func(w http.ResponseWriter, _ graphQLCall, _ int) {
		w.Header().Set("X-RateLimit-Reset", strconv.FormatInt(reset, 10))
		_, _ = w.Write([]byte(`{"errors":[{"type":"RATE_LIMITED","message":"API rate limit exceeded"}]}`))
	}}
	c := newGraphQLClient(t, s)
	for range 2 {
		if _, err := c.ViewedFiles(context.Background(), "acme/widgets", 1); !errors.Is(err, ErrRateLimited) {
			t.Fatalf("err = %v, want ErrRateLimited", err)
		}
	}
	if len(s.calls) != 1 {
		t.Fatalf("GitHub calls = %d, want 1 (the pause must hold the second)", len(s.calls))
	}
	if until := c.rateLimitedUntil(); until.Unix() != reset {
		t.Fatalf("paused until %v, want the reset %d", until, reset)
	}
}

func TestSetFilesViewedBatchesOneMutation(t *testing.T) {
	s := &graphQLServer{reply: func(w http.ResponseWriter, call graphQLCall, n int) {
		if n == 1 {
			_, _ = w.Write([]byte(filesPage("PR_1", "abc", false, "", "a.go=UNVIEWED")))
			return
		}
		_, _ = w.Write([]byte(`{"data":{"f0":{"clientMutationId":null},"f1":{"clientMutationId":null}}}`))
	}}
	c := newGraphQLClient(t, s)
	ctx := context.Background()
	if _, err := c.ViewedFiles(ctx, "acme/widgets", 412); err != nil {
		t.Fatal(err)
	}

	weird := `src/"x" {y}.go`
	err := c.SetFilesViewed(ctx, "acme/widgets", 412, []ViewedChange{{"a.go", true}, {weird, false}})
	if err != nil {
		t.Fatal(err)
	}
	if len(s.calls) != 2 || len(s.paths) != 2 {
		t.Fatalf("calls %v, want the read and ONE mutation and no REST lookup", s.paths)
	}
	m := s.calls[1]
	for _, want := range []string{
		"f0: markFileAsViewed(input: {pullRequestId: $id, path: $p0})",
		"f1: unmarkFileAsViewed(input: {pullRequestId: $id, path: $p1})",
	} {
		if !strings.Contains(m.Query, want) {
			t.Errorf("mutation %q lacks %q", m.Query, want)
		}
	}
	if strings.Contains(m.Query, "a.go") || strings.Contains(m.Query, "{y}") {
		t.Errorf("a path reached the query text: %q", m.Query)
	}
	want := map[string]any{"id": "PR_1", "p0": "a.go", "p1": weird}
	if !reflect.DeepEqual(m.Variables, want) {
		t.Errorf("variables %v, want %v", m.Variables, want)
	}
}

func TestSetFilesViewedResolvesTheNodeID(t *testing.T) {
	s := &graphQLServer{
		rest: map[string]string{"GET /repos/acme/widgets/pulls/7": `{"node_id":"PR_7"}`},
		reply: func(w http.ResponseWriter, call graphQLCall, _ int) {
			if call.Variables["id"] != "PR_7" {
				t.Errorf("id = %v, want the REST node id", call.Variables["id"])
			}
			_, _ = w.Write([]byte(`{"data":{"f0":{"clientMutationId":null}}}`))
		},
	}
	c := newGraphQLClient(t, s)
	for range 2 {
		if err := c.SetFilesViewed(context.Background(), "acme/widgets", 7, []ViewedChange{{"a.go", true}}); err != nil {
			t.Fatal(err)
		}
	}
	want := []string{"GET /repos/acme/widgets/pulls/7", "POST /api/graphql", "POST /api/graphql"}
	if !reflect.DeepEqual(s.paths, want) {
		t.Fatalf("calls %v, want %v (the id is looked up once)", s.paths, want)
	}
}

// A path GitHub refused fails the call with its sentinel and names the path.
func TestSetFilesViewedReportsTheFailedPath(t *testing.T) {
	s := &graphQLServer{
		rest: map[string]string{"GET /repos/acme/widgets/pulls/7": `{"node_id":"PR_7"}`},
		reply: func(w http.ResponseWriter, _ graphQLCall, _ int) {
			_, _ = w.Write([]byte(`{"data":{"f0":{"clientMutationId":null},"f1":null},` +
				`"errors":[{"type":"FORBIDDEN","path":["f1"],"message":"Resource not accessible by integration"}]}`))
		},
	}
	err := newGraphQLClient(t, s).SetFilesViewed(context.Background(), "acme/widgets", 7,
		[]ViewedChange{{"a.go", true}, {"b.ts", true}})
	if !errors.Is(err, ErrForbidden) || !strings.Contains(err.Error(), " at b.ts:") {
		t.Fatalf("err = %v, want ErrForbidden naming b.ts", err)
	}
}

func TestSetFilesViewedRefusesBeforeNetwork(t *testing.T) {
	s := &graphQLServer{reply: func(http.ResponseWriter, graphQLCall, int) {}}
	c := newGraphQLClient(t, s)
	tooMany := make([]ViewedChange, MaxViewedBatch+1)
	for i := range tooMany {
		tooMany[i] = ViewedChange{Path: strconv.Itoa(i)}
	}
	for name, tc := range map[string]struct {
		c       *Client
		changes []ViewedChange
	}{
		"none":       {c, nil},
		"too many":   {c, tooMany},
		"empty path": {c, []ViewedChange{{"a.go", true}, {"", true}}},
		"no token":   {New("", "http://unused", nil), []ViewedChange{{"a.go", true}}},
	} {
		if err := tc.c.SetFilesViewed(context.Background(), "acme/widgets", 1, tc.changes); err == nil {
			t.Errorf("%s: no error", name)
		}
	}
	if len(s.paths) != 0 {
		t.Fatalf("reached GitHub: %v", s.paths)
	}
}

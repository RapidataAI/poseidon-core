package ghclient

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestMergePullRequestFallsBackToMergeAsyncForStacks(t *testing.T) {
	asyncMergePoll = time.Millisecond
	const (
		stacked  = `{"errors":[{"type":"UNPROCESSABLE","message":"This pull request is part of a stack and must be merged using the asynchronous merge REST API."}]}`
		bottom   = `[{"pull_requests":[{"number":7,"state":"open"},{"number":8,"state":"open"}]}]`
		upstack  = `[{"pull_requests":[{"number":6,"state":"open"},{"number":5,"state":"closed"},{"number":7,"state":"open"}]}]`
		pending  = `{"status":"pending","details":{"message":"Merge request enqueued.","uuid":"u1"}}`
		merged   = `{"status":"merged","details":{"message":"Pull request was merged.","sha":"m"}}`
		failed   = `{"status":"failed","details":{"message":"Head branch was modified."}}`
		conflict = `{"message":"Pull request is closed"}`
	)
	type reply struct {
		code int
		body string
	}
	cases := []struct {
		name       string
		graphQL    string
		stacks     string
		put        reply
		poll       string
		wantErr    string
		wantRESTed []string
	}{
		{name: "not stacked", graphQL: `{"errors":[{"message":"Base branch was modified."}]}`,
			wantErr: "Base branch was modified."},
		{name: "merges after polling", graphQL: stacked, stacks: bottom, put: reply{202, pending}, poll: merged,
			wantRESTed: []string{"GET /repos/octo/widgets/stacks", "PUT /repos/octo/widgets/pulls/7/merge-async",
				"GET /repos/octo/widgets/pulls/7/merge-async/u1"}},
		{name: "earlier request still running", graphQL: stacked, stacks: bottom, put: reply{409, pending}, poll: merged},
		{name: "already merged", graphQL: stacked, stacks: bottom, put: reply{200, merged}},
		{name: "open downstack", graphQL: stacked, stacks: upstack, wantErr: "stacked on open #6",
			wantRESTed: []string{"GET /repos/octo/widgets/stacks"}},
		{name: "refused", graphQL: stacked, stacks: bottom, put: reply{400, conflict}, wantErr: "Pull request is closed"},
		{name: "failed", graphQL: stacked, stacks: bottom, put: reply{202, pending}, poll: failed,
			wantErr: "Head branch was modified."},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var rested []string
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch route := r.Method + " " + r.URL.Path; {
				case route == "GET /repos/octo/widgets/pulls/7":
					_, _ = w.Write([]byte(`{"node_id":"PR_7"}`))
				case route == "POST /api/graphql":
					_, _ = w.Write([]byte(tc.graphQL))
				case route == "GET /repos/octo/widgets/stacks":
					rested = append(rested, route)
					_, _ = w.Write([]byte(tc.stacks))
				case route == "PUT /repos/octo/widgets/pulls/7/merge-async":
					rested = append(rested, route)
					w.WriteHeader(tc.put.code)
					_, _ = w.Write([]byte(tc.put.body))
				case strings.HasPrefix(route, "GET /repos/octo/widgets/pulls/7/merge-async/"):
					rested = append(rested, route)
					_, _ = w.Write([]byte(tc.poll))
				default:
					http.NotFound(w, r)
				}
			}))
			defer srv.Close()
			err := New("tok", srv.URL, srv.Client()).MergePullRequest(context.Background(), "octo/widgets", 7, "SQUASH", "h")
			switch {
			case tc.wantErr == "" && err != nil:
				t.Fatalf("err = %v, want merged", err)
			case tc.wantErr != "" && (err == nil || !strings.Contains(err.Error(), tc.wantErr)):
				t.Fatalf("err = %v, want %q", err, tc.wantErr)
			case tc.wantRESTed != nil && !slices.Equal(rested, tc.wantRESTed):
				t.Fatalf("REST calls = %v, want %v", rested, tc.wantRESTed)
			}
		})
	}
}

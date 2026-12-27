package webhook

import (
	"net/http"
	"reflect"
	"testing"

	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
)

// Every PR transition reaches linkPR and every CI event reaches LinkCommitCI with its head SHA;
// a CI event with no SHA is a no-op.
func TestPRLinkAndCommitCIDispatch(t *testing.T) {
	for _, tc := range []struct {
		name, event, body string
		status            int
		want              []any
	}{
		{"opened", "pull_request", `{"action":"opened","number":9,"pull_request":{"number":9,"draft":true,"title":"Add thing",
			"html_url":"https://github.com/example-org/test/pull/9","head":{"ref":"feat/y","sha":"abc123"}},
			"repository":{"full_name":"example-org/test"},"sender":{"login":"alice","type":"User"}}`,
			http.StatusNoContent, []any{PRLinkEvent{Provider: "github", Repo: "example-org/test", Number: 9, Action: "opened",
				Draft: true, Title: "Add thing", URL: "https://github.com/example-org/test/pull/9", HeadSHA: "abc123",
				Branch: "feat/y", Author: "alice", AuthorID: "u-alice", AuthorTrusted: true}}},
		{"merged", "pull_request", `{"action":"closed","number":42,"pull_request":{"number":42,"merged":true,"title":"t","html_url":"u",
			"head":{"ref":"b","sha":"deadbeef"}},"repository":{"full_name":"example-org/test"},"sender":{"login":"alice","type":"User"}}`,
			http.StatusNoContent, []any{PRLinkEvent{Provider: "github", Repo: "example-org/test", Number: 42, Action: "closed",
				Merged: true, Title: "t", URL: "u", HeadSHA: "deadbeef", Branch: "b",
				Author: "alice", AuthorID: "u-alice", AuthorTrusted: true}}},
		{"synchronize", "pull_request", `{"action":"synchronize","number":9,"pull_request":{"number":9,"title":"t","html_url":"u",
			"head":{"ref":"b","sha":"newsha"}},"repository":{"full_name":"example-org/test"},"sender":{"login":"alice","type":"User"}}`,
			http.StatusNoContent, []any{PRLinkEvent{Provider: "github", Repo: "example-org/test", Number: 9, Action: "synchronize",
				Title: "t", URL: "u", HeadSHA: "newsha", Branch: "b",
				Author: "alice", AuthorID: "u-alice", AuthorTrusted: true}}},
		{"check suite", "check_suite", `{"action":"completed","check_suite":{"head_sha":"suitesha","status":"completed","conclusion":"success"},
			"repository":{"full_name":"example-org/test"}}`,
			http.StatusAccepted, []any{moduleapi.CommitCIEvent{Provider: "github", Repo: "example-org/test", SHA: "suitesha",
				Kind: "check_suite", Status: "completed", Conclusion: "success"}}},
		{"status, by its top-level SHA", "status", `{"sha":"statussha","state":"success","context":"ci/unit","repository":{"full_name":"example-org/test"}}`,
			http.StatusAccepted, []any{moduleapi.CommitCIEvent{Provider: "github", Repo: "example-org/test", SHA: "statussha",
				Kind: "commit_status", Name: "ci/unit", Status: "completed", Conclusion: "success"}}},
		{"check run, by its suite's SHA", "check_run",
			`{"action":"completed","check_run":{"name":"build","check_suite":{"id":12,"head_sha":"nestedsha"}},"repository":{"full_name":"example-org/test"}}`,
			http.StatusAccepted, []any{moduleapi.CommitCIEvent{Provider: "github", Repo: "example-org/test", SHA: "nestedsha",
				Kind: "check_run", Name: "build", Status: "completed", SuiteID: 12}}},
		{"CI without a SHA", "check_suite", `{"action":"completed","check_suite":{},"repository":{"full_name":"example-org/test"}}`,
			http.StatusNoContent, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h, r := newHarness("", false)
			if w := post(t, h, tc.event, tc.body, sign([]byte(tc.body))); w.Code != tc.status {
				t.Fatalf("status = %d, want %d", w.Code, tc.status)
			}
			got := prOrCI(r.settle(func(got []any) bool { return len(prOrCI(got)) >= len(tc.want) }))
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("recorded %+v, want %+v", got, tc.want)
			}
		})
	}
}

func prOrCI(got []any) []any {
	var out []any
	for _, g := range got {
		switch g.(type) {
		case PRLinkEvent, moduleapi.CommitCIEvent:
			out = append(out, g)
		}
	}
	return out
}

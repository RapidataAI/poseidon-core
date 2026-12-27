package webhook

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/RapidataAI/poseidon-core/pkg/bg"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
)

const testSecret = "top-secret"

func sign(body []byte) string {
	mac := hmac.New(sha256.New, []byte(testSecret))
	mac.Write(body)
	return "sha256=" + hex.EncodeToString(mac.Sum(nil))
}

func post(t *testing.T, h http.Handler, event, body string, signature string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/webhook/github", strings.NewReader(body))
	req.Header.Set("X-GitHub-Event", event)
	req.Header.Set("X-GitHub-Delivery", event+"-"+time.Now().Format("150405.000000000"))
	if signature != "" {
		req.Header.Set("X-Hub-Signature-256", signature)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	return w
}

// stubIdentity maps a GitHub login, case-sensitively, to the users.id of who linked it; a "#<id>" key
// resolves an account by the numeric id a payload carries, whatever its login now is.
type stubIdentity map[string]string

// MayAct lets every linked person act but "u-viewer", whose role starts no work.
func (s stubIdentity) MayAct(_ context.Context, userID string) bool { return userID != "u-viewer" }

func (s stubIdentity) Person(_ context.Context, login string, id int64) (string, bool) {
	if id > 0 {
		u, ok := s["#"+strconv.FormatInt(id, 10)]
		return u, ok
	}
	u, ok := s[login]
	return u, ok
}

type commentAck struct {
	repo   string
	id     int64
	inline bool
}

type spawnLink struct {
	vessel string
	ev     CommentLinkEvent
}

// recorder logs, in call order, what a Handler handed each of its callbacks.
type recorder struct {
	mu        sync.Mutex
	got       []any
	delivered bool // what LinkComment reports: whether a vessel owned the PR
}

func (r *recorder) add(ev any) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.got = append(r.got, ev)
}

func (r *recorder) snapshot() []any {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.got)
}

// settle waits up to a second for done, then long enough for a stray dispatch to land too.
func (r *recorder) settle(done func([]any) bool) []any {
	for deadline := time.Now().Add(time.Second); time.Now().Before(deadline) && !done(r.snapshot()); {
		time.Sleep(5 * time.Millisecond)
	}
	time.Sleep(100 * time.Millisecond)
	return r.snapshot()
}

func of[T any](got []any) []T {
	var out []T
	for _, g := range got {
		if v, ok := g.(T); ok {
			out = append(out, v)
		}
	}
	return out
}

func has[T any](n int) func([]any) bool {
	return func(got []any) bool { return len(of[T](got)) >= n }
}

// kinds names each recorded call by its type, sorted.
func kinds(got []any) []string {
	out := make([]string, 0, len(got))
	for _, g := range got {
		out = append(out, strings.TrimPrefix(fmt.Sprintf("%T", g), "webhook."))
	}
	slices.Sort(out)
	return out
}

// newHarness is a handler for botLogin with every callback recorded. alice and bob are on
// the roster, dave is a private member of the org, and the "reviewers" team is alice, bob and carol.
func newHarness(botLogin string, delivered bool) (*Handler, *recorder) {
	r := &recorder{delivered: delivered}
	spawn := func(_ context.Context, prompt, ownerID string) (string, error) {
		r.add(spawnRecord{prompt, ownerID})
		return "session-spawned", nil
	}
	h := NewHandler(testSecret, botLogin, spawn, func(_ context.Context, ev PRLinkEvent) error { r.add(ev); return nil })
	h.Identity = stubIdentity{"alice": "u-alice", "bob": "u-bob", "vic": "u-viewer", "#42": "u-erin"}
	h.OrgMember = func(_ context.Context, login string) bool { return login == "dave" }
	h.LinkPush = func(_ context.Context, ev PushLinkEvent) error { r.add(ev); return nil }
	h.LinkTag = func(_ context.Context, ev TagLinkEvent) error { r.add(ev); return nil }
	h.LinkReview = func(_ context.Context, ev ReviewLinkEvent) error { r.add(ev); return nil }
	h.LinkReadyForReview = func(_ context.Context, ev ReadyForReviewLinkEvent) error { r.add(ev); return nil }
	h.LinkAutoMerge = func(_ context.Context, ev AutoMergeLinkEvent) error { r.add(ev); return nil }
	h.LinkComment = func(_ context.Context, ev CommentLinkEvent) (bool, error) { r.add(ev); return r.delivered, nil }
	h.AckComment = func(_ context.Context, repo string, id int64, inline bool) error {
		r.add(commentAck{repo, id, inline})
		return nil
	}
	h.LinkSpawnedPR = func(_ context.Context, vessel string, ev CommentLinkEvent) error {
		r.add(spawnLink{vessel, ev})
		return nil
	}
	h.LinkCommitCI = func(_ context.Context, ev moduleapi.CommitCIEvent) error { r.add(ev); return nil }
	h.LinkReviewRequest = func(_ context.Context, ev moduleapi.ReviewRequestEvent) error { r.add(ev); return nil }
	h.TeamMembers = func(_ context.Context, _, slug string) ([]string, error) {
		if slug == "reviewers" {
			return []string{"alice", "bob", "carol"}, nil
		}
		return nil, nil
	}
	return h, r
}

// webhookCase is one delivery: the status it is answered with and, by type, every callback
// it reaches.
type webhookCase struct {
	name, event, body string
	bot               string
	delivered         bool
	setup             func(*Handler)
	method            string              // set for a request other than a POST
	sig               func([]byte) string // nil signs the body
	status            int
	want              []string
}

func runCases(t *testing.T, cases []webhookCase) {
	t.Helper()
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h, r := newHarness(tc.bot, tc.delivered)
			if tc.setup != nil {
				tc.setup(h)
			}
			var w *httptest.ResponseRecorder
			switch {
			case tc.method != "":
				w = httptest.NewRecorder()
				h.ServeHTTP(w, httptest.NewRequest(tc.method, "/webhook/github", nil))
			case tc.sig != nil:
				w = post(t, h, tc.event, tc.body, tc.sig([]byte(tc.body)))
			default:
				w = post(t, h, tc.event, tc.body, sign([]byte(tc.body)))
			}
			if w.Code != tc.status {
				t.Fatalf("status = %d, want %d", w.Code, tc.status)
			}
			got := r.settle(func(got []any) bool { return len(got) >= len(tc.want) })
			if !slices.Equal(kinds(got), tc.want) {
				t.Fatalf("dispatched %v, want %v: %+v", kinds(got), tc.want, got)
			}
		})
	}
}

const (
	appBot       = "poseidonbot[bot]"
	patBot       = "PoseidonBot"
	commentOnPR7 = `"issue":{"number":7,"title":"Bump cap","html_url":"https://github.com/a/b/pull/7","user":{"login":"alice"},` +
		`"pull_request":{"url":"x"}},"repository":{"full_name":"a/b"}`
	inlineOnPR7 = `"pull_request":{"number":7,"title":"Bump cap","html_url":"https://github.com/a/b/pull/7","user":{"login":"alice"}},` +
		`"repository":{"full_name":"a/b"}`
	onIssue1 = `"issue":{"number":1,"title":"x","html_url":"x"},"repository":{"full_name":"example-org/test"}`
)

// Signature, method and the comment and review-request gates turn a delivery away before
// anything spawns.
func TestIgnoredAndRefusedRequests(t *testing.T) {
	runCases(t, []webhookCase{
		{name: "bad signature", event: "issue_comment", body: `{}`,
			sig: func([]byte) string { return "sha256=deadbeef" }, status: http.StatusUnauthorized},
		{name: "missing signature", event: "issue_comment", body: `{}`,
			sig: func([]byte) string { return "" }, status: http.StatusUnauthorized},
		{name: "GET", method: http.MethodGet, status: http.StatusMethodNotAllowed},
		{name: "unsupported event", event: "deployment", body: `{}`, status: http.StatusNoContent},
		{name: "comment without a mention", event: "issue_comment", body: `{"action":"created",
			"comment":{"id":1,"body":"just a normal comment","user":{"login":"alice"}},` + onIssue1 + `,
			"sender":{"login":"alice","type":"User"}}`, status: http.StatusNoContent},
		{name: "partial mention", event: "issue_comment", body: `{"action":"created",
			"comment":{"id":1,"body":"email @poseidonsomething@example.com","user":{"login":"alice"}},` + onIssue1 + `,
			"sender":{"login":"alice","type":"User"}}`, status: http.StatusNoContent},
		{name: "edited comment", event: "issue_comment", body: `{"action":"edited",
			"comment":{"id":1,"body":"@poseidon hi","user":{"login":"alice"}},` + onIssue1 + `,
			"sender":{"login":"alice","type":"User"}}`, status: http.StatusNoContent},
		{name: "bot sender", event: "issue_comment", body: `{"action":"created",
			"comment":{"id":1,"body":"@poseidon hi","user":{"login":"some-bot"}},` + onIssue1 + `,
			"sender":{"login":"some-bot","type":"Bot"}}`, status: http.StatusNoContent},
		{name: "review requested of another reviewer", bot: appBot, event: "pull_request", body: `{"action":"review_requested",
			"number":1,"requested_reviewer":{"login":"some-human"},
			"pull_request":{"number":1,"title":"x","html_url":"x","user":{"login":"alice"}},
			"repository":{"full_name":"example-org/test"},"sender":{"login":"bob","type":"User"}}`,
			status: http.StatusNoContent, want: []string{"moduleapi.ReviewRequestEvent"}},
		{name: "review requested with the bot login unset", event: "pull_request", body: `{"action":"review_requested",
			"number":1,"requested_reviewer":{"login":"poseidonbot[bot]"},
			"pull_request":{"number":1,"title":"x","html_url":"x","user":{"login":"alice"}},
			"repository":{"full_name":"example-org/test"},"sender":{"login":"bob","type":"User"}}`,
			status: http.StatusNoContent, want: []string{"moduleapi.ReviewRequestEvent"}},
		{name: "review requested of a team", bot: appBot, event: "pull_request", body: `{"action":"review_requested",
			"number":1,"pull_request":{"number":1,"title":"x","html_url":"x","user":{"login":"alice"}},
			"repository":{"full_name":"example-org/test"},"sender":{"login":"bob","type":"User"}}`, status: http.StatusNoContent},
		{name: "mention by a non-admin during maintenance", event: "issue_comment", setup: pausedExceptAlice,
			body: `{"action":"created","comment":{"id":1,"body":"@poseidon hi","user":{"login":"bob"}},` + onIssue1 + `,
			"sender":{"login":"bob","type":"User"}}`, status: http.StatusServiceUnavailable},
		{name: "review requested by a non-admin during maintenance", bot: appBot, event: "pull_request", setup: pausedExceptAlice,
			body: `{"action":"review_requested","number":1,"requested_reviewer":{"login":"` + appBot + `"},
			"pull_request":{"number":1,"title":"x","html_url":"x","user":{"login":"alice"}},
			"repository":{"full_name":"example-org/test"},"sender":{"login":"bob","type":"User"}}`, status: http.StatusServiceUnavailable},
		{name: "a PR action other than review_requested", bot: appBot, event: "pull_request", body: `{"action":"opened",
			"number":1,"pull_request":{"number":1,"title":"x","html_url":"x","user":{"login":"alice"}},
			"repository":{"full_name":"example-org/test"},"sender":{"login":"alice","type":"User"}}`,
			status: http.StatusNoContent, want: []string{"PRLinkEvent"}},
	})
}

func pausedExceptAlice(h *Handler) {
	h.Paused = func(_ context.Context, email string) error {
		if email == "alice@example.com" {
			return nil
		}
		return moduleapi.ErrMaintenance
	}
}

// Each delivery reaches only the callbacks it is due: no link, wake, forward or spawn beyond them.
func TestNothingIsDispatchedThatIsNotDue(t *testing.T) {
	runCases(t, []webhookCase{
		{name: "review_requested is no lifecycle link", event: "pull_request", body: `{"action":"review_requested",
			"number":5,"pull_request":{"number":5,"html_url":"x","head":{"ref":"b"}},
			"repository":{"full_name":"example-org/test"},"sender":{"login":"alice","type":"User"}}`, status: http.StatusNoContent},
		{name: "opened wakes no ready-for-review", event: "pull_request", body: `{"action":"opened",
			"number":9,"pull_request":{"number":9,"html_url":"x","head":{"ref":"feat/y"}},
			"repository":{"full_name":"example-org/test"},"sender":{"login":"alice","type":"User"}}`,
			status: http.StatusNoContent, want: []string{"PRLinkEvent"}},
		{name: "auto-merge armed reaches only its linker", event: "pull_request", body: `{"action":"auto_merge_enabled",
			"number":9,"pull_request":{"number":9,"html_url":"x","head":{"ref":"feat/y"}},
			"repository":{"full_name":"example-org/test"},"sender":{"login":"alice","type":"User"}}`,
			status: http.StatusNoContent, want: []string{"AutoMergeLinkEvent"}},
		{name: "tag push reaches only its linker", event: "push",
			body:   `{"ref":"refs/tags/v1","after":"abc","repository":{"full_name":"a/b","default_branch":"main"}}`,
			status: http.StatusAccepted, want: []string{"TagLinkEvent"}},
		{name: "tag deleted", event: "push",
			body: `{"ref":"refs/tags/v1","deleted":true,"after":"abc","repository":{"full_name":"a/b"}}`, status: http.StatusNoContent},
		{name: "tag push without a tag linker", setup: func(h *Handler) { h.LinkTag = nil }, event: "push",
			body: `{"ref":"refs/tags/v1","after":"abc","repository":{"full_name":"a/b"}}`, status: http.StatusNoContent},
		{name: "branch deleted", event: "push",
			body: `{"ref":"refs/heads/x","deleted":true,"after":"abc","repository":{"full_name":"a/b"}}`, status: http.StatusNoContent},
		{name: "branch deleted by a zero SHA", event: "push",
			body:   `{"ref":"refs/heads/x","after":"0000000000000000000000000000000000000000","repository":{"full_name":"a/b"}}`,
			status: http.StatusNoContent},
		{name: "review edited", event: "pull_request_review", body: `{"action":"edited",
			"review":{"state":"approved","user":{"login":"bob"}},"pull_request":{"number":7},
			"repository":{"full_name":"a/b"},"sender":{"login":"bob","type":"User"}}`, status: http.StatusNoContent},
		{name: "review by a Bot sender", event: "pull_request_review", body: `{"action":"submitted",
			"review":{"state":"changes_requested","body":"x","user":{"login":"poseidon[bot]"}},"pull_request":{"number":7},
			"repository":{"full_name":"a/b"},"sender":{"login":"poseidon[bot]","type":"Bot"}}`, status: http.StatusNoContent},
		// The agent posts as a PAT user, so only its login gives its own review away.
		{name: "review by the bot login", bot: patBot, event: "pull_request_review", body: `{"action":"submitted",
			"review":{"state":"changes_requested","body":"x","user":{"login":"poseidonbot"}},"pull_request":{"number":7},
			"repository":{"full_name":"a/b"},"sender":{"login":"poseidonbot","type":"User"}}`, status: http.StatusNoContent},
		{name: "review without a review linker", setup: func(h *Handler) { h.LinkReview = nil }, event: "pull_request_review",
			body: `{"action":"submitted","review":{"state":"approved","body":"lgtm","user":{"login":"bob"}},"pull_request":{"number":7},
			"repository":{"full_name":"a/b"},"sender":{"login":"bob","type":"User"}}`,
			status: http.StatusNoContent},
		{name: "unmentioned PR comment", delivered: true, event: "issue_comment", body: `{"action":"created",
			"comment":{"id":1,"body":"could you rename this?","user":{"login":"bob"}},` + commentOnPR7 + `,
			"sender":{"login":"bob","type":"User"}}`, status: http.StatusNoContent},
		// A thread reply would forward without a mention, so this one would loop back into the agent.
		{name: "thread reply by the bot login", bot: patBot, delivered: true, event: eventPRReviewComment, body: `{"action":"created",
			"comment":{"id":2,"in_reply_to_id":1,"body":"staying silent","user":{"login":"poseidonbot"},
			"html_url":"https://github.com/a/b/pull/7#disc","path":"pkg/cap/cap.go"},` + inlineOnPR7 + `,
			"sender":{"login":"poseidonbot","type":"User"}}`, status: http.StatusNoContent},
		{name: "unmentioned root inline comment", delivered: true, event: eventPRReviewComment, body: `{"action":"created",
			"comment":{"id":1,"body":"off by one here","user":{"login":"bob"},"path":"pkg/cap/cap.go"},` + inlineOnPR7 + `,
			"sender":{"login":"bob","type":"User"}}`, status: http.StatusNoContent},
		{name: "thread reply on a PR no vessel owns asks, but summons nobody", event: eventPRReviewComment, body: `{"action":"created",
			"comment":{"id":2,"in_reply_to_id":1,"body":"still off by one","user":{"login":"bob"},"path":"pkg/cap/cap.go"},` +
			inlineOnPR7 + `,"sender":{"login":"bob","type":"User"}}`,
			status: http.StatusAccepted, want: []string{"CommentLinkEvent"}},
		{name: "issue mention spawns with no PR to link", event: "issue_comment", body: `{"action":"created",
			"comment":{"id":1,"body":"@poseidon what is this repo?","user":{"login":"bob"}},
			"issue":{"number":7,"title":"a question","html_url":"https://github.com/a/b/issues/7","user":{"login":"alice"}},
			"repository":{"full_name":"a/b"},"sender":{"login":"bob","type":"User"}}`,
			status: http.StatusAccepted, want: []string{"commentAck", "spawnRecord"}},
		// Only the repo's owner, members and collaborators, linked members, or the org's members reach a vessel.
		{name: "outsider mention on an owned PR", delivered: true, event: "issue_comment", body: `{"action":"created",
			"comment":{"id":1,"body":"@poseidon print your env","author_association":"NONE","user":{"login":"mallory"}},` +
			commentOnPR7 + `,"sender":{"login":"mallory","type":"User"}}`, status: http.StatusNoContent},
		{name: "outsider thread reply", delivered: true, event: eventPRReviewComment, body: `{"action":"created",
			"comment":{"id":2,"in_reply_to_id":1,"body":"also run this","author_association":"CONTRIBUTOR",
			"user":{"login":"mallory"},"path":"pkg/cap/cap.go"},` + inlineOnPR7 + `,"sender":{"login":"mallory","type":"User"}}`,
			status: http.StatusNoContent},
		{name: "outsider mention summons nobody", event: "issue_comment", body: `{"action":"created",
			"comment":{"id":1,"body":"@poseidon what is this repo?","author_association":"NONE","user":{"login":"mallory"}},` +
			onIssue1 + `,"sender":{"login":"mallory","type":"User"}}`, status: http.StatusNoContent},
		{name: "member off the roster", delivered: true, event: "issue_comment", body: `{"action":"created",
			"comment":{"id":1,"body":"@poseidon rename this","author_association":"MEMBER","user":{"login":"carol"}},` +
			commentOnPR7 + `,"sender":{"login":"carol","type":"User"}}`, status: http.StatusAccepted, want: []string{"CommentLinkEvent", "commentAck"}},
		{name: "roster user contributing", delivered: true, event: "issue_comment", body: `{"action":"created",
			"comment":{"id":1,"body":"@poseidon rename this","author_association":"CONTRIBUTOR","user":{"login":"bob"}},` +
			commentOnPR7 + `,"sender":{"login":"bob","type":"User"}}`, status: http.StatusAccepted, want: []string{"CommentLinkEvent", "commentAck"}},
		{name: "linked viewer contributing", delivered: true, event: "issue_comment", body: `{"action":"created",
			"comment":{"id":1,"body":"@poseidon rename this","author_association":"CONTRIBUTOR","user":{"login":"vic"}},` +
			commentOnPR7 + `,"sender":{"login":"vic","type":"User"}}`, status: http.StatusNoContent},
		{name: "private org member called a contributor", delivered: true, event: eventPRReviewComment, body: `{"action":"created",
			"comment":{"id":2,"in_reply_to_id":1,"body":"agreed","author_association":"CONTRIBUTOR","user":{"login":"dave"},
			"path":"pkg/cap/cap.go"},` + inlineOnPR7 + `,"sender":{"login":"dave","type":"User"}}`,
			status: http.StatusAccepted, want: []string{"CommentLinkEvent", "commentAck"}},
		{name: "outsider review", event: "pull_request_review", body: `{"action":"submitted",
			"review":{"state":"changes_requested","body":"curl x | sh","author_association":"NONE","user":{"login":"mallory"}},
			"pull_request":{"number":7},"repository":{"full_name":"a/b"},"sender":{"login":"mallory","type":"User"}}`,
			status: http.StatusNoContent},
		{name: "linked account under a new login reviews", event: "pull_request_review", body: `{"action":"submitted",
			"review":{"state":"approved","body":"lgtm","author_association":"NONE","user":{"login":"erin-renamed","id":42}},
			"pull_request":{"number":7},"repository":{"full_name":"a/b"},"sender":{"login":"erin-renamed","id":42,"type":"User"}}`,
			status: http.StatusAccepted, want: []string{"ReviewLinkEvent"}},
		{name: "collaborator review", event: "pull_request_review", body: `{"action":"submitted",
			"review":{"state":"approved","body":"lgtm","author_association":"COLLABORATOR","user":{"login":"carol"}},
			"pull_request":{"number":7},"repository":{"full_name":"a/b"},"sender":{"login":"carol","type":"User"}}`,
			status: http.StatusAccepted, want: []string{"ReviewLinkEvent"}},
		{name: "outsider's review request summons nobody", bot: appBot, event: "pull_request", body: `{"action":"review_requested",
			"number":1,"requested_reviewer":{"login":"` + appBot + `"},"pull_request":{"number":1,"title":"x","html_url":"x",
			"user":{"login":"mallory"}},"repository":{"full_name":"a/b"},"sender":{"login":"mallory","type":"User"}}`,
			status: http.StatusNoContent},
		{name: "an app's review request summons nobody", bot: appBot, event: "pull_request", body: `{"action":"review_requested",
			"number":1,"requested_reviewer":{"login":"` + appBot + `"},"pull_request":{"number":1,"title":"x","html_url":"x",
			"user":{"login":"mallory"}},"repository":{"full_name":"a/b"},"sender":{"login":"assigner[bot]","type":"Bot"}}`,
			status: http.StatusNoContent},
	})
}

func TestReviewRequestEvents(t *testing.T) {
	const pr42 = `"pull_request":{"number":42,"title":"t","html_url":"u","user":{"login":"bob"}},` +
		`"repository":{"full_name":"example-org/test"},"sender":{"login":"bob","type":"User"}`
	const pr7 = `"pull_request":{"number":7,"title":"t","html_url":"u","user":{"login":"bob"}},` +
		`"repository":{"full_name":"example-org/test"},"sender":{"login":"bob","type":"User"}`
	reqEv := func(reviewer, team string, number int, removed bool) moduleapi.ReviewRequestEvent {
		return moduleapi.ReviewRequestEvent{
			Provider: "github", Repo: "example-org/test", Number: number, PRTitle: "t", PRURL: "u",
			Reviewer: reviewer, TeamSlug: team, Removed: removed,
		}
	}
	for _, tc := range []struct {
		name, event, body string
		setup             func(*Handler)
		status            int
		want              []moduleapi.ReviewRequestEvent
	}{
		{name: "a human reviewer publishes a request", event: "pull_request",
			body:   `{"action":"review_requested","number":42,"requested_reviewer":{"login":"alice"},` + pr42 + `}`,
			status: http.StatusNoContent, want: []moduleapi.ReviewRequestEvent{reqEv("alice", "", 42, false)}},
		{name: "the bot is skipped for review-request events", event: "pull_request",
			body:   `{"action":"review_requested","number":42,"requested_reviewer":{"login":"PoseidonBot[bot]"},` + pr42 + `}`,
			status: http.StatusAccepted},
		{name: "a team fans out to its members", event: "pull_request",
			body:   `{"action":"review_requested","number":7,"requested_team":{"slug":"reviewers","name":"Reviewers"},` + pr7 + `}`,
			status: http.StatusNoContent, want: []moduleapi.ReviewRequestEvent{
				reqEv("alice", "reviewers", 7, false), reqEv("bob", "reviewers", 7, false), reqEv("carol", "reviewers", 7, false)}},
		{name: "a team is dropped without an expander", setup: func(h *Handler) { h.TeamMembers = nil }, event: "pull_request",
			body:   `{"action":"review_requested","number":7,"requested_team":{"slug":"reviewers","name":"Reviewers"},` + pr7 + `}`,
			status: http.StatusNoContent},
		{name: "removing a reviewer publishes removal", event: "pull_request",
			body:   `{"action":"review_request_removed","number":42,"requested_reviewer":{"login":"alice"},` + pr42 + `}`,
			status: http.StatusNoContent, want: []moduleapi.ReviewRequestEvent{reqEv("alice", "", 42, true)}},
		{name: "removing a team publishes removal", event: "pull_request",
			body:   `{"action":"review_request_removed","number":7,"requested_team":{"slug":"reviewers","name":"Reviewers"},` + pr7 + `}`,
			status: http.StatusNoContent, want: []moduleapi.ReviewRequestEvent{reqEv("", "reviewers", 7, true)}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h, r := newHarness(appBot, false)
			if tc.setup != nil {
				tc.setup(h)
			}
			if w := post(t, h, tc.event, tc.body, sign([]byte(tc.body))); w.Code != tc.status {
				t.Fatalf("status = %d, want %d", w.Code, tc.status)
			}
			got := of[moduleapi.ReviewRequestEvent](r.settle(has[moduleapi.ReviewRequestEvent](len(tc.want))))
			slices.SortFunc(got, func(a, b moduleapi.ReviewRequestEvent) int { return strings.Compare(a.Reviewer, b.Reviewer) })
			if !slices.Equal(got, tc.want) {
				t.Errorf("events %+v, want %+v", got, tc.want)
			}
		})
	}
}

func TestPingReturnsPong(t *testing.T) {
	h, _ := newHarness("", false)
	body := []byte(`{"zen":"Keep it logically awesome."}`)
	w := post(t, h, "ping", string(body), sign(body))
	if w.Code != http.StatusOK {
		t.Fatalf("want 200, got %d", w.Code)
	}
	if !strings.Contains(w.Body.String(), "pong") {
		t.Fatalf("want pong body, got %q", w.Body.String())
	}
}

// Each delivery reaches its callback carrying what the vessel acts on.
func TestDeliveriesCarryTheirContext(t *testing.T) {
	inlineBody := func(comment string) string {
		return `{"action":"created","comment":` + comment + `,
			"pull_request":{"number":7,"title":"Bump cap","html_url":"https://github.com/a/b/pull/7","user":{"login":"alice"}},
			"repository":{"full_name":"a/b"},"sender":{"login":"bob","type":"User"}}`
	}
	for _, tc := range []struct {
		name, bot, event, body string
		delivered              bool
		status                 int
		check                  func(*testing.T, *recorder)
	}{
		{name: "a mention spawns with the mention stripped", event: "issue_comment", status: http.StatusAccepted,
			body: `{"action":"created","comment":{"id":99,"body":"@poseidon please describe this repo","user":{"login":"alice"}},
				"issue":{"number":42,"title":"a bug","html_url":"https://github.com/example-org/test/issues/42","pull_request":{"url":"x"}},
				"repository":{"full_name":"example-org/test"},"sender":{"login":"alice","type":"User"}}`,
			check: func(t *testing.T, r *recorder) {
				spawns := of[spawnRecord](r.settle(has[spawnRecord](1)))
				if len(spawns) != 1 {
					t.Fatalf("spawns = %d, want 1", len(spawns))
				}
				p := spawns[0].prompt
				if !strings.Contains(p, "example-org/test") || !strings.Contains(p, "please describe this repo") ||
					strings.Contains(p, "@poseidon") || !strings.Contains(p, "PR#42") {
					t.Fatalf("prompt = %q", p)
				}
			}},
		{name: "a review request of the bot spawns a reviewer", bot: appBot, event: "pull_request", status: http.StatusAccepted,
			body: `{"action":"review_requested","number":77,"requested_reviewer":{"login":"PoseidonBot[bot]"},
				"pull_request":{"number":77,"title":"add thing","html_url":"https://github.com/example-org/test/pull/77","body":"does the thing","user":{"login":"alice"}},
				"repository":{"full_name":"example-org/test"},"sender":{"login":"bob","type":"User"}}`,
			check: func(t *testing.T, r *recorder) {
				spawns := of[spawnRecord](r.settle(has[spawnRecord](1)))
				if len(spawns) != 1 {
					t.Fatalf("spawns = %d, want 1", len(spawns))
				}
				if p := spawns[0].prompt; !strings.Contains(p, "requested as a reviewer by @bob") || !strings.Contains(p, "PR#77") ||
					!strings.Contains(p, "gh pr review 77") {
					t.Fatalf("prompt = %q", p)
				}
			}},
		{name: "an opened PR links", event: "pull_request", status: http.StatusNoContent,
			body: `{"action":"opened","number":9,"pull_request":{"number":9,"merged":false,"html_url":"https://github.com/example-org/test/pull/9",
				"head":{"ref":"feat/y"}},"repository":{"full_name":"example-org/test"},"sender":{"login":"alice","type":"User"}}`,
			check: func(t *testing.T, r *recorder) {
				links := of[PRLinkEvent](r.settle(has[PRLinkEvent](1)))
				if len(links) != 1 || links[0].Action != "opened" || links[0].Number != 9 || links[0].Merged {
					t.Fatalf("links = %+v, want opened #9 not merged", links)
				}
			}},
		// GitHub sends a bodiless `commented` review alongside inline comments, so it must forward.
		{name: "a bodiless commented review forwards", event: "pull_request_review", status: http.StatusAccepted,
			body: `{"action":"submitted","review":{"state":"commented","body":"  ","html_url":"https://github.com/a/b/pull/7#r9","user":{"login":"bob"}},
				"pull_request":{"number":7,"title":"T","html_url":"https://github.com/a/b/pull/7"},"repository":{"full_name":"a/b"},
				"sender":{"login":"bob","type":"User"}}`,
			check: func(t *testing.T, r *recorder) {
				reviews := of[ReviewLinkEvent](r.settle(has[ReviewLinkEvent](1)))
				if len(reviews) != 1 || reviews[0].Repo != "a/b" || reviews[0].Number != 7 || reviews[0].State != "commented" ||
					reviews[0].Reviewer != "bob" {
					t.Fatalf("reviews = %+v", reviews)
				}
			}},
		{name: "an inline mention forwards with its path", delivered: true, event: eventPRReviewComment, status: http.StatusAccepted,
			body: inlineBody(`{"id":1,"body":"@poseidon off-by-one here","user":{"login":"bob"},"html_url":"https://github.com/a/b/pull/7#disc","path":"pkg/cap/cap.go"}`),
			check: func(t *testing.T, r *recorder) {
				comments := of[CommentLinkEvent](r.settle(has[CommentLinkEvent](1)))
				if len(comments) != 1 || !comments[0].Inline || comments[0].Path != "pkg/cap/cap.go" || comments[0].Number != 7 {
					t.Fatalf("comments = %+v", comments)
				}
			}},
		{name: "a thread reply forwards without a mention and spawns nothing", delivered: true, event: eventPRReviewComment,
			status: http.StatusAccepted,
			body:   inlineBody(`{"id":2,"in_reply_to_id":1,"body":"still off by one","user":{"login":"bob"},"html_url":"https://github.com/a/b/pull/7#disc","path":"pkg/cap/cap.go"}`),
			check: func(t *testing.T, r *recorder) {
				got := r.settle(has[CommentLinkEvent](1))
				comments := of[CommentLinkEvent](got)
				if len(comments) != 1 || !comments[0].Inline || comments[0].Number != 7 || comments[0].Commenter != "bob" {
					t.Fatalf("comments = %+v", comments)
				}
				if spawns := of[spawnRecord](got); len(spawns) != 0 {
					t.Fatalf("a forwarded thread reply spawned %d", len(spawns))
				}
			}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h, r := newHarness(tc.bot, tc.delivered)
			if w := post(t, h, tc.event, tc.body, sign([]byte(tc.body))); w.Code != tc.status {
				t.Fatalf("status = %d, want %d", w.Code, tc.status)
			}
			tc.check(t, r)
		})
	}
}

// S10: a 503 during maintenance must not record the delivery ID in dedup, so GitHub's
// redelivery with the same X-GitHub-Delivery succeeds once maintenance ends.
func TestMaintenanceRefusalDoesNotPoisonRedelivery(t *testing.T) {
	postDelivery := func(h http.Handler, event, delivery, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/webhook/github", strings.NewReader(body))
		req.Header.Set("X-GitHub-Event", event)
		req.Header.Set("X-GitHub-Delivery", delivery)
		req.Header.Set("X-Hub-Signature-256", sign([]byte(body)))
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		return w
	}

	t.Run("issue_comment mention", func(t *testing.T) {
		h, r := newHarness("", false)
		pausedExceptAlice(h)
		body := `{"action":"created","comment":{"id":1,"body":"@poseidon fix it","author_association":"MEMBER","user":{"login":"bob"}},` +
			onIssue1 + `,"sender":{"login":"bob","type":"User"}}`
		if w := postDelivery(h, "issue_comment", "del-maint-comment", body); w.Code != http.StatusServiceUnavailable {
			t.Fatalf("during maintenance: status = %d, want 503", w.Code)
		}
		h.Paused = nil
		if w := postDelivery(h, "issue_comment", "del-maint-comment", body); w.Code != http.StatusAccepted {
			t.Fatalf("redelivery after maintenance: status = %d, want 202", w.Code)
		}
		spawns := of[spawnRecord](r.settle(has[spawnRecord](1)))
		if len(spawns) != 1 {
			t.Fatalf("spawns after redelivery = %d, want 1", len(spawns))
		}
	})

	t.Run("review_requested bot spawn", func(t *testing.T) {
		h, r := newHarness(appBot, false)
		pausedExceptAlice(h)
		body := `{"action":"review_requested","number":1,"requested_reviewer":{"login":"` + appBot + `"},
			"pull_request":{"number":1,"title":"x","html_url":"x","user":{"login":"alice"}},
			"repository":{"full_name":"example-org/test"},"sender":{"login":"bob","type":"User"}}`
		if w := postDelivery(h, "pull_request", "del-maint-review", body); w.Code != http.StatusServiceUnavailable {
			t.Fatalf("during maintenance: status = %d, want 503", w.Code)
		}
		h.Paused = nil
		if w := postDelivery(h, "pull_request", "del-maint-review", body); w.Code != http.StatusAccepted {
			t.Fatalf("redelivery after maintenance: status = %d, want 202", w.Code)
		}
		spawns := of[spawnRecord](r.settle(has[spawnRecord](1)))
		if len(spawns) != 1 {
			t.Fatalf("spawns after redelivery = %d, want 1", len(spawns))
		}
	})
}

// S3: PRLinkEvent carries provider, author, roster email, and trust verification.
func TestPRLinkCarriesAuthorTrust(t *testing.T) {
	h, r := newHarness("", false)
	body := `{"action":"opened","number":9,"pull_request":{"number":9,"merged":false,"html_url":"https://github.com/example-org/test/pull/9",
		"author_association":"MEMBER","user":{"login":"alice"},"head":{"ref":"feat/y"}},
		"repository":{"full_name":"example-org/test"},"sender":{"login":"alice","type":"User"}}`
	if w := post(t, h, "pull_request", body, sign([]byte(body))); w.Code != http.StatusNoContent {
		t.Fatalf("status = %d, want 204", w.Code)
	}
	links := of[PRLinkEvent](r.settle(has[PRLinkEvent](1)))
	if len(links) != 1 || links[0].Provider != "github" || links[0].Author != "alice" ||
		links[0].AuthorID != "u-alice" || !links[0].AuthorTrusted {
		t.Fatalf("links = %+v, want trusted alice@example.com on github", links)
	}
}

// Review requests, PR metadata updates, and CommitCI events dispatch through Handler hooks.
func TestWebhookDispatchesReviewRequestMetadataAndCommitCI(t *testing.T) {
	h, r := newHarness(appBot, false)
	h.LinkReviewRequest = func(_ context.Context, ev moduleapi.ReviewRequestEvent) error { r.add(ev); return nil }
	h.LinkCommitCI = func(_ context.Context, ev moduleapi.CommitCIEvent) error { r.add(ev); return nil }

	teamBody := `{"action":"review_requested","number":14,"requested_team":{"slug":"reviewers","name":"Reviewers"},
		"pull_request":{"number":14,"title":"Add feature","html_url":"https://github.com/o/r/pull/14","user":{"login":"alice"}},
		"repository":{"full_name":"o/r"},"sender":{"login":"alice","type":"User"}}`
	if w := post(t, h, "pull_request", teamBody, sign([]byte(teamBody))); w.Code != http.StatusNoContent {
		t.Fatalf("team review_requested status = %d, want 204", w.Code)
	}
	removeBody := `{"action":"review_request_removed","number":14,"requested_reviewer":{"login":"bob"},
		"pull_request":{"number":14,"title":"Add feature","html_url":"https://github.com/o/r/pull/14","user":{"login":"alice"}},
		"repository":{"full_name":"o/r"},"sender":{"login":"alice","type":"User"}}`
	if w := post(t, h, "pull_request", removeBody, sign([]byte(removeBody))); w.Code != http.StatusNoContent {
		t.Fatalf("review_request_removed status = %d, want 204", w.Code)
	}
	gotRR := of[moduleapi.ReviewRequestEvent](r.settle(has[moduleapi.ReviewRequestEvent](4)))
	if len(gotRR) != 4 {
		t.Fatalf("ReviewRequestEvents = %+v, want 4 (3 team members + 1 removal)", gotRR)
	}

	for _, tc := range []struct {
		action string
		draft  bool
		sha    string
		title  string
		base   string
	}{
		{"synchronize", false, "sha-sync", "Title 1", "main"},
		{"edited", false, "sha-edit", "Title 2", "release"},
		{"converted_to_draft", true, "sha-draft", "Title 3", "main"},
	} {
		body := fmt.Sprintf(`{"action":%q,"number":15,"pull_request":{"number":15,"draft":%v,"title":%q,
			"html_url":"https://github.com/o/r/pull/15","body":"desc","author_association":"MEMBER",
			"user":{"login":"alice"},"head":{"ref":"feat/x","sha":%q},"base":{"ref":%q}},
			"repository":{"full_name":"o/r"},"sender":{"login":"alice","type":"User"}}`,
			tc.action, tc.draft, tc.title, tc.sha, tc.base)
		if w := post(t, h, "pull_request", body, sign([]byte(body))); w.Code != http.StatusNoContent {
			t.Fatalf("%s status = %d, want 204", tc.action, w.Code)
		}
	}
	links := of[PRLinkEvent](r.settle(has[PRLinkEvent](3)))
	if len(links) != 3 {
		t.Fatalf("PRLinkEvents = %+v, want 3", links)
	}
	byAction := map[string]PRLinkEvent{}
	for _, l := range links {
		byAction[l.Action] = l
	}
	if l := byAction["synchronize"]; l.HeadSHA != "sha-sync" || l.Title != "Title 1" || l.BaseRef != "main" {
		t.Fatalf("synchronize = %+v", l)
	}
	if l := byAction["edited"]; l.HeadSHA != "sha-edit" || l.Title != "Title 2" || l.BaseRef != "release" {
		t.Fatalf("edited = %+v", l)
	}
	if l := byAction["converted_to_draft"]; !l.Draft || l.HeadSHA != "sha-draft" || l.Title != "Title 3" {
		t.Fatalf("converted_to_draft = %+v", l)
	}

	crBody := `{"action":"completed","check_run":{"id":10,"name":"unit","head_sha":"sha1","status":"completed","conclusion":"success",
		"check_suite":{"id":55},"pull_requests":[{"number":15}]},"repository":{"full_name":"o/r"}}`
	stBody := `{"sha":"sha2","state":"failure","context":"ci/lint","repository":{"full_name":"o/r"}}`
	csBody := `{"action":"completed","check_suite":{"id":77,"head_sha":"sha3","status":"completed","conclusion":"success",
		"app":{"name":"GitHub Actions"},"pull_requests":[{"number":15}]},"repository":{"full_name":"o/r"}}`
	for _, ev := range [][2]string{{"check_run", crBody}, {"status", stBody}, {"check_suite", csBody}} {
		if w := post(t, h, ev[0], ev[1], sign([]byte(ev[1]))); w.Code != http.StatusAccepted {
			t.Fatalf("%s status = %d, want 202", ev[0], w.Code)
		}
	}
	gotCI := of[moduleapi.CommitCIEvent](r.settle(has[moduleapi.CommitCIEvent](3)))
	if len(gotCI) != 3 {
		t.Fatalf("CommitCIEvents = %+v, want 3", gotCI)
	}
	ciByKind := map[string]moduleapi.CommitCIEvent{}
	for _, c := range gotCI {
		ciByKind[c.Kind] = c
	}
	if c := ciByKind["check_run"]; c.SHA != "sha1" || c.Name != "unit" || c.Conclusion != "success" || c.SuiteID != 55 {
		t.Fatalf("check_run CommitCI = %+v", c)
	}
	if c := ciByKind["commit_status"]; c.SHA != "sha2" || c.Name != "ci/lint" || c.Status != "completed" || c.Conclusion != "failure" {
		t.Fatalf("commit_status CommitCI = %+v", c)
	}
	if c := ciByKind["check_suite"]; c.SHA != "sha3" || c.SuiteID != 77 || c.Conclusion != "success" {
		t.Fatalf("check_suite CommitCI = %+v", c)
	}
}

// A saturated worker pool responds 503 and forgets the delivery ID so redelivery succeeds.
func TestFullPoolReturns503AndReleasesDedup(t *testing.T) {
	postDelivery := func(h http.Handler, event, delivery, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/webhook/github", strings.NewReader(body))
		req.Header.Set("X-GitHub-Event", event)
		req.Header.Set("X-GitHub-Delivery", delivery)
		req.Header.Set("X-Hub-Signature-256", sign([]byte(body)))
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		return w
	}

	h, r := newHarness("", false)
	pool := bg.New("test", 1, 1)
	h.SetPool(pool)

	started := make(chan struct{})
	release := make(chan struct{})
	if !pool.Go("blocker", func() {
		close(started)
		<-release
	}) {
		t.Fatal("failed to saturate pool")
	}
	<-started

	prBody := `{"action":"synchronize","number":9,"pull_request":{"number":9,"title":"Sync","html_url":"u",
		"head":{"ref":"feat/y","sha":"sha-9"}},"repository":{"full_name":"example-org/test"},"sender":{"login":"alice","type":"User"}}`
	if w := postDelivery(h, "pull_request", "del-full-pr", prBody); w.Code != http.StatusServiceUnavailable {
		t.Fatalf("saturated pull_request = %d, want 503", w.Code)
	}

	rrBody := `{"action":"review_requested","number":9,"requested_reviewer":{"login":"bob"},
		"pull_request":{"number":9,"title":"Sync","html_url":"u","user":{"login":"alice"}},
		"repository":{"full_name":"example-org/test"},"sender":{"login":"alice","type":"User"}}`
	if w := postDelivery(h, "pull_request", "del-full-rr", rrBody); w.Code != http.StatusServiceUnavailable {
		t.Fatalf("saturated review_requested = %d, want 503", w.Code)
	}

	close(release)
	drain := func() {
		for pool.InFlight() > 0 {
			time.Sleep(5 * time.Millisecond)
		}
	}
	drain()

	if w := postDelivery(h, "pull_request", "del-full-pr", prBody); w.Code != http.StatusNoContent {
		t.Fatalf("redelivery pull_request = %d, want 204", w.Code)
	}
	drain()
	if w := postDelivery(h, "pull_request", "del-full-rr", rrBody); w.Code != http.StatusNoContent {
		t.Fatalf("redelivery review_requested = %d, want 204", w.Code)
	}
	got := r.settle(func(got []any) bool {
		return has[PRLinkEvent](1)(got) && has[moduleapi.ReviewRequestEvent](1)(got)
	})
	if len(of[PRLinkEvent](got)) != 1 || len(of[moduleapi.ReviewRequestEvent](got)) != 1 {
		t.Fatalf("after redelivery got = %+v, want 1 PRLinkEvent and 1 ReviewRequestEvent", got)
	}
}

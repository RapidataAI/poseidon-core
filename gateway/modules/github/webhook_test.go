package github

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/RapidataAI/poseidon-core/gateway/modules/github/internal/ghclient"
	"github.com/RapidataAI/poseidon-core/gateway/modules/github/webhook"
	"github.com/RapidataAI/poseidon-core/pkg/bg"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi/moduletest"
	"github.com/RapidataAI/poseidon-core/pkg/vcsbus"
)

const webhookTestSecret = "top-secret"

func postGitHub(t *testing.T, h http.Handler, event, body string) int {
	t.Helper()
	mac := hmac.New(sha256.New, []byte(webhookTestSecret))
	mac.Write([]byte(body))
	r := httptest.NewRequest(http.MethodPost, "/webhook/github", strings.NewReader(body))
	r.Header.Set("X-GitHub-Event", event)
	r.Header.Set("X-Hub-Signature-256", "sha256="+hex.EncodeToString(mac.Sum(nil)))
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w.Code
}

type busTap struct {
	mu        sync.Mutex
	events    []any
	delivered bool
	got       chan struct{}
}

func tapBus(bus *vcsbus.Bus) *busTap {
	tap := &busTap{got: make(chan struct{}, 16)}
	note := func(ev any) {
		tap.mu.Lock()
		tap.events = append(tap.events, ev)
		tap.mu.Unlock()
		tap.got <- struct{}{}
	}
	bus.OnPR(func(_ context.Context, ev moduleapi.PREvent) error { note(ev); return nil })
	bus.OnPush(func(_ context.Context, ev moduleapi.PushEvent) error { note(ev); return nil })
	bus.OnReview(func(_ context.Context, ev moduleapi.ReviewEvent) error { note(ev); return nil })
	bus.OnReviewRequest(func(_ context.Context, ev moduleapi.ReviewRequestEvent) error { note(ev); return nil })
	bus.OnReadyForReview(func(_ context.Context, ev moduleapi.ReadyForReviewEvent) error { note(ev); return nil })
	bus.OnComment(func(_ context.Context, ev moduleapi.CommentEvent) (bool, error) {
		note(ev)
		tap.mu.Lock()
		defer tap.mu.Unlock()
		return tap.delivered, nil
	})
	bus.OnCheckSuiteCompleted(func(_ context.Context, ev moduleapi.CheckSuiteEvent) error { note(ev); return nil })
	bus.OnCommitCI(func(_ context.Context, ev moduleapi.CommitCIEvent) error { note(ev); return nil })
	return tap
}

func (tap *busTap) wait(t *testing.T, n int) []any {
	t.Helper()
	for range n {
		select {
		case <-tap.got:
		case <-time.After(2 * time.Second):
			t.Fatalf("waited for %d bus events; got %v", n, tap.taken())
		}
	}
	return tap.taken()
}

func (tap *busTap) setDelivered(d bool) {
	tap.mu.Lock()
	defer tap.mu.Unlock()
	tap.delivered = d
}

func (tap *busTap) taken() []any {
	tap.mu.Lock()
	defer tap.mu.Unlock()
	out := tap.events
	tap.events = nil
	return out
}

// webhookHost serves the module's webhook; bob linked GitHub account 7 in Poseidon.
func webhookHost(t *testing.T, bus *vcsbus.Bus, p *moduletest.VCSProvider) http.Handler {
	t.Helper()
	host := moduletest.New(t, New(), moduletest.WithVCS(bus), moduletest.WithVCSProvider(p),
		moduletest.WithEnv("GITHUB_WEBHOOK_SECRET", webhookTestSecret))
	bob, err := host.Users().Ensure(context.Background(), "bob@example.com", "Bob")
	if err != nil {
		t.Fatal(err)
	}
	if err := host.Users().Link(context.Background(), bob.ID, moduleapi.Account{Kind: IdentityKind, Issuer: defaultHost, ExternalID: "7"}); err != nil {
		t.Fatal(err)
	}
	return host.Handler(nil)
}

func TestGitHubWebhookPublishesOnTheVCSBus(t *testing.T) {
	bus := vcsbus.New()
	tap := tapBus(bus)
	p := &moduletest.VCSProvider{}
	h := webhookHost(t, bus, p)

	cases := []struct {
		name, event, body string
		status            int
		want              []any
	}{
		{"merged PR", "pull_request", `{"action":"closed","number":42,
			"pull_request":{"number":42,"merged":true,"body":"🔗 Session","html_url":"https://github.com/example-org/test/pull/42",
				"author_association":"MEMBER","user":{"login":"alice"},"head":{"ref":"fix/x"}},
			"repository":{"full_name":"example-org/test"},"sender":{"login":"alice","type":"User"}}`,
			http.StatusNoContent, []any{moduleapi.PREvent{
				Provider: "github", Repo: "example-org/test", Number: 42, Action: "closed", Merged: true,
				Branch: "fix/x", URL: "https://github.com/example-org/test/pull/42", Body: "🔗 Session",
				Author: "alice", AuthorTrusted: true,
			}}},
		{"ready for review", "pull_request", `{"action":"ready_for_review","number":33,
			"pull_request":{"number":33,"title":"Ship it","html_url":"https://github.com/example-org/test/pull/33",
				"draft":false,"author_association":"MEMBER","user":{"login":"alice"},"head":{"ref":"feat/ship"}},
			"repository":{"full_name":"example-org/test"},"sender":{"login":"alice","type":"User"}}`,
			http.StatusNoContent, []any{
				moduleapi.PREvent{
					Provider: "github", Repo: "example-org/test", Number: 33, Action: "ready_for_review", Branch: "feat/ship",
					Title: "Ship it", URL: "https://github.com/example-org/test/pull/33",
					Author: "alice", AuthorTrusted: true,
				},
				moduleapi.ReadyForReviewEvent{
					Provider: "github", Repo: "example-org/test", Number: 33, Branch: "feat/ship", PRTitle: "Ship it",
					PRURL: "https://github.com/example-org/test/pull/33",
				},
			}},
		{"synchronize PR", "pull_request", `{"action":"synchronize","number":44,
			"pull_request":{"number":44,"title":"Sync PR","html_url":"https://github.com/example-org/test/pull/44",
				"draft":false,"author_association":"MEMBER","user":{"login":"alice"},
				"head":{"ref":"feat/sync","sha":"sha-sync"},"base":{"ref":"main"}},
			"repository":{"full_name":"example-org/test"},"sender":{"login":"alice","type":"User"}}`,
			http.StatusNoContent, []any{moduleapi.PREvent{
				Provider: "github", Repo: "example-org/test", Number: 44, Action: "synchronize",
				Branch: "feat/sync", HeadSHA: "sha-sync", Title: "Sync PR", BaseRef: "main",
				URL:    "https://github.com/example-org/test/pull/44",
				Author: "alice", AuthorTrusted: true,
			}}},
		{"edited PR", "pull_request", `{"action":"edited","number":45,
			"pull_request":{"number":45,"title":"Updated title","body":"new body","html_url":"https://github.com/example-org/test/pull/45",
				"draft":false,"author_association":"MEMBER","user":{"login":"alice"},
				"head":{"ref":"feat/edit","sha":"sha-edit"},"base":{"ref":"main"}},
			"repository":{"full_name":"example-org/test"},"sender":{"login":"alice","type":"User"}}`,
			http.StatusNoContent, []any{moduleapi.PREvent{
				Provider: "github", Repo: "example-org/test", Number: 45, Action: "edited",
				Branch: "feat/edit", HeadSHA: "sha-edit", Title: "Updated title", BaseRef: "main",
				URL: "https://github.com/example-org/test/pull/45", Body: "new body",
				Author: "alice", AuthorTrusted: true,
			}}},
		{"converted_to_draft PR", "pull_request", `{"action":"converted_to_draft","number":46,
			"pull_request":{"number":46,"title":"WIP","html_url":"https://github.com/example-org/test/pull/46",
				"draft":true,"author_association":"MEMBER","user":{"login":"alice"},
				"head":{"ref":"feat/draft","sha":"sha-draft"},"base":{"ref":"main"}},
			"repository":{"full_name":"example-org/test"},"sender":{"login":"alice","type":"User"}}`,
			http.StatusNoContent, []any{moduleapi.PREvent{
				Provider: "github", Repo: "example-org/test", Number: 46, Action: "converted_to_draft", Draft: true,
				Branch: "feat/draft", HeadSHA: "sha-draft", Title: "WIP", BaseRef: "main",
				URL:    "https://github.com/example-org/test/pull/46",
				Author: "alice", AuthorTrusted: true,
			}}},
		{"review requested", "pull_request", `{"action":"review_requested","number":47,
			"requested_reviewer":{"login":"bob"},
			"pull_request":{"number":47,"title":"Please review","html_url":"https://github.com/example-org/test/pull/47",
				"user":{"login":"alice"}},
			"repository":{"full_name":"example-org/test"},"sender":{"login":"alice","type":"User"}}`,
			http.StatusNoContent, []any{moduleapi.ReviewRequestEvent{
				Provider: "github", Repo: "example-org/test", Number: 47, PRTitle: "Please review",
				PRURL: "https://github.com/example-org/test/pull/47", Reviewer: "bob",
			}}},
		{"push", "push", `{"ref":"refs/heads/feat/x","after":"abc123","deleted":false,
			"repository":{"full_name":"example-org/test","default_branch":"main"}}`,
			http.StatusAccepted, []any{moduleapi.PushEvent{
				Provider: "github", Repo: "example-org/test", Branch: "feat/x", SHA: "abc123", DefaultBranch: "main",
			}}},
		{"review", "pull_request_review", `{"action":"submitted",
			"review":{"id":9,"body":"fix the cap","state":"changes_requested","html_url":"https://github.com/a/b/pull/7#r1",
				"author_association":"MEMBER","user":{"login":"bob"}},
			"pull_request":{"number":7,"title":"Bump cap","html_url":"https://github.com/a/b/pull/7","head":{"ref":"feat/cap"}},
			"repository":{"full_name":"a/b"},"sender":{"login":"bob","type":"User"}}`,
			http.StatusAccepted, []any{moduleapi.ReviewEvent{
				Provider: "github", ID: 9, ReviewID: "9", Repo: "a/b", Number: 7, Branch: "feat/cap",
				State: "changes_requested", Body: "fix the cap", Reviewer: "bob",
				URL: "https://github.com/a/b/pull/7#r1", PRTitle: "Bump cap", PRURL: "https://github.com/a/b/pull/7",
			}}},
		{"check run", "check_run", `{"action":"completed",
			"check_run":{"id":11,"name":"test","head_sha":"cr-sha","status":"completed","conclusion":"success",
				"check_suite":{"id":88},"pull_requests":[{"number":44}]},
			"repository":{"full_name":"example-org/test"}}`,
			http.StatusAccepted, []any{moduleapi.CommitCIEvent{
				Provider: "github", Repo: "example-org/test", SHA: "cr-sha", Kind: "check_run",
				Name: "test", Status: "completed", Conclusion: "success", SuiteID: 88, PRNumbers: []int{44},
			}}},
		{"commit status", "status", `{"sha":"st-sha","state":"failure","context":"ci/build",
			"repository":{"full_name":"example-org/test"}}`,
			http.StatusAccepted, []any{moduleapi.CommitCIEvent{
				Provider: "github", Repo: "example-org/test", SHA: "st-sha", Kind: "commit_status",
				Name: "ci/build", Status: "completed", Conclusion: "failure",
			}}},
		{"check suite", "check_suite", `{"action":"completed",
			"check_suite":{"id":55,"head_sha":"abc123","status":"completed","conclusion":"failure","app":{"name":"GitHub Actions"},"pull_requests":[{"number":5494}]},
			"repository":{"full_name":"example-org/example-backend"}}`,
			http.StatusAccepted, []any{
				moduleapi.CheckSuiteEvent{
					Provider: "github", Repo: "example-org/example-backend", SHA: "abc123", Conclusion: "failure",
					App: "GitHub Actions", PRNumbers: []int{5494},
				},
				moduleapi.CommitCIEvent{
					Provider: "github", Repo: "example-org/example-backend", SHA: "abc123", Kind: "check_suite",
					Name: "GitHub Actions", Status: "completed", Conclusion: "failure", SuiteID: 55, PRNumbers: []int{5494},
				},
			}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if code := postGitHub(t, h, tc.event, tc.body); code != tc.status {
				t.Fatalf("status = %d, want %d", code, tc.status)
			}
			got := tap.wait(t, len(tc.want))
			if len(got) != len(tc.want) {
				t.Fatalf("published %#v, want %#v", got, tc.want)
			}
			for _, w := range tc.want {
				if !slices.ContainsFunc(got, func(g any) bool { return reflect.DeepEqual(g, w) }) {
					t.Fatalf("published %#v, missing %#v", got, w)
				}
			}
		})
	}

	comment := `{"action":"created",
		"comment":{"id":1,"body":"@poseidon could you rename this?","author_association":"MEMBER","user":{"login":"bob","id":7},
			"html_url":"https://github.com/a/b/pull/7#c1"},
		"issue":{"number":7,"title":"Bump cap","html_url":"https://github.com/a/b/pull/7","user":{"login":"alice"},"pull_request":{"url":"x"}},
		"repository":{"full_name":"a/b"},"sender":{"login":"bob","type":"User"}}`
	t.Run("comment a vessel took", func(t *testing.T) {
		tap.setDelivered(true)
		if code := postGitHub(t, h, "issue_comment", comment); code != http.StatusAccepted {
			t.Fatalf("status = %d, want 202", code)
		}
		got := tap.wait(t, 1)
		want := moduleapi.CommentEvent{
			Provider: "github", ID: 1, CommentID: "1", Repo: "a/b", Number: 7, PRTitle: "Bump cap",
			PRURL: "https://github.com/a/b/pull/7", Commenter: "bob", Body: "@poseidon could you rename this?",
			URL: "https://github.com/a/b/pull/7#c1",
		}
		if !reflect.DeepEqual(got[0], want) {
			t.Fatalf("published %#v, want %#v", got[0], want)
		}
		time.Sleep(50 * time.Millisecond)
		if got := p.Summons(); len(got) != 0 {
			t.Fatalf("a delivered comment also spawned a vessel: %+v", got)
		}
	})
	t.Run("comment nobody took summons a vessel", func(t *testing.T) {
		tap.setDelivered(false)
		if code := postGitHub(t, h, "issue_comment", comment); code != http.StatusAccepted {
			t.Fatalf("status = %d, want 202", code)
		}
		tap.wait(t, 1)
		deadline := time.Now().Add(2 * time.Second)
		for (len(p.Summons()) == 0 || len(p.Links()) == 0) && time.Now().Before(deadline) {
			time.Sleep(10 * time.Millisecond)
		}
		got := p.Summons()
		if len(got) != 1 || got[0].Provider != "github" || !strings.Contains(got[0].Prompt, "could you rename this?") {
			t.Fatalf("an undelivered @poseidon comment summoned %+v", got)
		}
		links := p.Links()
		wantLink := moduletest.LinkedPR{Provider: "github", Vessel: got[0].Vessel, Repo: "a/b", Number: 7, URL: "https://github.com/a/b/pull/7"}
		if len(links) != 1 || links[0] != wantLink {
			t.Fatalf("the summoned vessel was linked as %+v, want %+v", links, wantLink)
		}
	})
}

func TestGitHubWebhookIgnoresCheckSuitesNobodyHears(t *testing.T) {
	bus := vcsbus.New()
	gotCI := make(chan moduleapi.CommitCIEvent, 1)
	bus.OnCommitCI(func(_ context.Context, ev moduleapi.CommitCIEvent) error {
		gotCI <- ev
		return nil
	})
	host := moduletest.New(t, New(), moduletest.WithVCS(bus), moduletest.WithVCSProvider(&moduletest.VCSProvider{}),
		moduletest.WithEnv("GITHUB_WEBHOOK_SECRET", webhookTestSecret))
	h := host.Handler(nil)
	body := `{"action":"completed","check_suite":{"id":9,"head_sha":"abc","conclusion":"failure","pull_requests":[{"number":1}]},
		"repository":{"full_name":"o/r"}}`
	if code := postGitHub(t, h, "check_suite", body); code != http.StatusAccepted {
		t.Fatalf("status = %d, want 202 (CommitCI still publishes)", code)
	}
	select {
	case ev := <-gotCI:
		if ev.Kind != "check_suite" || ev.SHA != "abc" {
			t.Fatalf("CommitCI = %+v", ev)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for CommitCIEvent")
	}
	for _, ev := range host.Published() {
		if _, isSuite := ev.(moduleapi.CheckSuiteEvent); isSuite {
			t.Fatalf("unexpected CheckSuiteEvent published with no subscriber: %+v", ev)
		}
	}
}

func TestGitHubWebhookExpandsTeamReviewRequestViaGatewayClient(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/orgs/example-org/teams/core/members" {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`[{"login":"alice"},{"login":"bob"}]`))
			return
		}
		http.NotFound(w, r)
	}))
	t.Cleanup(srv.Close)

	bus := vcsbus.New()
	tap := tapBus(bus)
	host := moduletest.New(t, module{testGateway: ghclient.New("tok", srv.URL, srv.Client())},
		moduletest.WithVCS(bus), moduletest.WithVCSProvider(&moduletest.VCSProvider{}),
		moduletest.WithEnv("GITHUB_WEBHOOK_SECRET", webhookTestSecret))
	h := host.Handler(nil)

	body := `{"action":"review_requested","number":12,"requested_team":{"slug":"core","name":"Core"},
		"pull_request":{"number":12,"title":"Team review","html_url":"https://github.com/example-org/r/pull/12","user":{"login":"carol"}},
		"repository":{"full_name":"example-org/r"},"sender":{"login":"carol","type":"User"}}`
	if code := postGitHub(t, h, "pull_request", body); code != http.StatusNoContent {
		t.Fatalf("status = %d, want 204", code)
	}
	got := tap.wait(t, 2)
	want := []any{
		moduleapi.ReviewRequestEvent{
			Provider: "github", Repo: "example-org/r", Number: 12, PRTitle: "Team review",
			PRURL: "https://github.com/example-org/r/pull/12", Reviewer: "alice", TeamSlug: "core",
		},
		moduleapi.ReviewRequestEvent{
			Provider: "github", Repo: "example-org/r", Number: 12, PRTitle: "Team review",
			PRURL: "https://github.com/example-org/r/pull/12", Reviewer: "bob", TeamSlug: "core",
		},
	}
	for _, w := range want {
		if !slices.ContainsFunc(got, func(g any) bool { return reflect.DeepEqual(g, w) }) {
			t.Fatalf("published %#v, missing %#v", got, w)
		}
	}
}

func TestWebhookFullPoolReturns503AndReleasesDedup(t *testing.T) {
	bus := vcsbus.New()
	tap := tapBus(bus)
	host := moduletest.NewHost(t, New().Manifest(), moduletest.WithVCS(bus), moduletest.WithVCSProvider(&moduletest.VCSProvider{}))
	wh := newWebhook(webhookTestSecret, "", host, nil, nil, nil, nil)
	pool := bg.New("test", 1, 1)
	wh.SetPool(pool)

	started := make(chan struct{})
	release := make(chan struct{})
	if !pool.Go("blocker", func() {
		close(started)
		<-release
	}) {
		t.Fatal("failed to saturate pool")
	}
	<-started

	body := `{"action":"completed","check_run":{"id":1,"name":"ci","head_sha":"abc","status":"completed","conclusion":"success"},
		"repository":{"full_name":"o/r"}}`
	postWithDelivery := func(delivery string) int {
		mac := hmac.New(sha256.New, []byte(webhookTestSecret))
		mac.Write([]byte(body))
		r := httptest.NewRequest(http.MethodPost, "/webhook/github", strings.NewReader(body))
		r.Header.Set("X-GitHub-Event", "check_run")
		r.Header.Set("X-GitHub-Delivery", delivery)
		r.Header.Set("X-Hub-Signature-256", "sha256="+hex.EncodeToString(mac.Sum(nil)))
		w := httptest.NewRecorder()
		wh.ServeHTTP(w, r)
		return w.Code
	}

	if code := postWithDelivery("del-503"); code != http.StatusServiceUnavailable {
		t.Fatalf("saturated status = %d, want 503", code)
	}
	close(release)
	for pool.InFlight() > 0 {
		time.Sleep(5 * time.Millisecond)
	}
	if code := postWithDelivery("del-503"); code != http.StatusAccepted {
		t.Fatalf("redelivery status = %d, want 202", code)
	}
	got := tap.wait(t, 1)
	if len(got) != 1 {
		t.Fatalf("published = %+v, want 1 CommitCIEvent", got)
	}
}

func TestSharedDeliveryDedupFallbackAndForgetShareSameStore(t *testing.T) {
	d := newSharedDeliveryDedup(nil, time.Hour, 10)
	if _, ok := d.(*webhook.MemoryDedup); !ok {
		t.Fatalf("nil pool dedup type = %T, want *webhook.MemoryDedup", d)
	}
	if d.Seen("k1") {
		t.Fatal("first Seen(k1) = true, want false")
	}
	if !d.Seen("k1") {
		t.Fatal("second Seen(k1) = false, want true")
	}
	d.Forget("k1")
	if d.Seen("k1") {
		t.Fatal("Seen(k1) after Forget = true, want false")
	}
}

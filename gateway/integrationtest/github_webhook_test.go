package integrationtest

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/RapidataAI/poseidon-core/gateway/server/servertest"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi/moduletest"
)

const webhookSecret = "top-secret"

// A signed webhook from a trusted actor reaches core through the github module and the bus: the
// opening chat is woken and a merge folds the vessel's work-state to done. A bad signature or an
// untrusted reviewer wakes nobody.
func TestGitHubWebhookWakesTheOwningVessel(t *testing.T) {
	core := servertest.OpenCore(t)
	const name, repo = "session-gh-webhook", "example-org/gh-webhook"
	gh := compiledModule(t, "github")
	bus, wakes := core.TrackVCS(t, gh.Manifest().ID, name, "vcs@example.com", repo, 7, "feat/cap", "chat-7")
	h := moduletest.New(t, gh, moduletest.WithDB(moduletest.Database(t, gh)), moduletest.WithVCS(bus),
		moduletest.WithEnv("GITHUB_WEBHOOK_SECRET", webhookSecret)).Handler(nil)

	review := func(association string) string {
		return `{"action":"submitted","review":{"body":"fix the cap","state":"changes_requested","author_association":"` + association + `",
			"user":{"login":"mallory"}},
			"pull_request":{"number":7,"title":"Bump cap","html_url":"https://github.com/` + repo + `/pull/7","head":{"ref":"feat/cap"}},
			"repository":{"full_name":"` + repo + `"},"sender":{"login":"mallory","type":"User"}}`
	}
	merged := `{"action":"closed","number":7,"pull_request":{"number":7,"merged":true,
		"html_url":"https://github.com/` + repo + `/pull/7","head":{"ref":"feat/cap"}},
		"repository":{"full_name":"` + repo + `"},"sender":{"login":"alice","type":"User"}}`

	// Rows run in order: a row that wrongly woke would hand its wake to the next row expecting one.
	for _, tc := range []struct {
		name, event, body, secret string
		code                      int
		wake                      string
	}{
		{"bad signature", "pull_request_review", review("MEMBER"), "wrong-secret", http.StatusUnauthorized, ""},
		{"untrusted reviewer", "pull_request_review", review("NONE"), webhookSecret, http.StatusNoContent, ""},
		{"trusted reviewer", "pull_request_review", review("MEMBER"), webhookSecret, http.StatusAccepted,
			name + "/chat-7: A new review was just posted on one of your PRs."},
		{"merge", "pull_request", merged, webhookSecret, http.StatusNoContent, name + "/chat-7: One of your PRs was just merged."},
	} {
		if code := postSigned(h, tc.event, tc.body, tc.secret); code != tc.code {
			t.Fatalf("%s: status %d, want %d", tc.name, code, tc.code)
		}
		if tc.wake == "" {
			continue
		}
		if got := wakes.Next(t); got != tc.wake {
			t.Fatalf("%s: woke %q, want %q", tc.name, got, tc.wake)
		}
	}
	if ws := core.WorkState(t, name); ws != string(moduleapi.WorkDone) {
		t.Fatalf("work-state = %q, want done after the merge", ws)
	}
}

// postSigned delivers one webhook signed with secret, as GitHub would.
func postSigned(h http.Handler, event, body, secret string) int {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(body))
	r := httptest.NewRequest(http.MethodPost, "/webhook/github", strings.NewReader(body))
	r.Header.Set("X-GitHub-Event", event)
	r.Header.Set("X-Hub-Signature-256", "sha256="+hex.EncodeToString(mac.Sum(nil)))
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w.Code
}

// compiledModule is the compiled-in module id names: tests reach a module only through all.Core().
func compiledModule(t *testing.T, id string) moduleapi.Module {
	t.Helper()
	for _, m := range compiled() {
		if m.Manifest().ID == id {
			return m
		}
	}
	t.Fatalf("module %s is not compiled in", id)
	return nil
}

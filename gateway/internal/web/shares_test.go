package web

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/RapidataAI/poseidon-core/gateway/internal/extpoints"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
)

// TestListMembershipRoutesAreDistinctFromDelete pins the two removal routes
// apart. Taking a shared chat out of your own sidebar must land on DELETE
// /api/chats/{id}/list, which only drops the caller's share row — never on
// DELETE /api/chats/{id}, which archives the conversation and tears its pod down
// when the caller happens to be the author. Both are "DELETE on a chat" and one
// wrong wildcard match away from each other, so the wiring is worth a test.
func TestListMembershipRoutesAreDistinctFromDelete(t *testing.T) {
	mux := (&sessionsHandler{}).buildChatMux()
	cases := []struct {
		method  string
		path    string
		pattern string
	}{
		{http.MethodPost, "/api/chats/session-abc123/list", "POST /api/chats/{id}/list"},
		{http.MethodDelete, "/api/chats/session-abc123/list", "DELETE /api/chats/{id}/list"},
		{http.MethodDelete, "/api/chats/session-abc123", "DELETE /api/chats/{id}"},
	}
	for _, tc := range cases {
		t.Run(tc.method+" "+tc.path, func(t *testing.T) {
			_, pattern := mux.Handler(httptest.NewRequest(tc.method, tc.path, nil))
			if pattern != tc.pattern {
				t.Fatalf("matched %q, want %q", pattern, tc.pattern)
			}
		})
	}
}

// TestOnlyAskingForAccessSkipsTheChatGate: a caller without a grant reaches the ask, and
// nothing else on the chat, declining included.
func TestOnlyAskingForAccessSkipsTheChatGate(t *testing.T) {
	cases := []struct {
		method, sub string
		skips       bool
	}{
		{http.MethodPost, "access-request", true},
		{http.MethodGet, "access-request", false},
		{http.MethodDelete, "access-request/someone@example.com", false},
		{http.MethodPost, "shares", false},
		{http.MethodGet, "", false},
	}
	for _, tc := range cases {
		r := httptest.NewRequest(tc.method, "/api/chats/session-abc123/"+tc.sub, nil)
		if got := isAccessRequest(r, tc.sub); got != tc.skips {
			t.Errorf("%s %q: isAccessRequest = %v, want %v", tc.method, tc.sub, got, tc.skips)
		}
	}
	mux := (&sessionsHandler{}).buildChatMux()
	for path, pattern := range map[string]string{
		"POST /api/chats/session-abc123/access-request":       "POST /api/chats/{id}/access-request",
		"DELETE /api/chats/session-abc123/access-request/u-a": "DELETE /api/chats/{id}/access-request/{user}",
	} {
		method, p, _ := strings.Cut(path, " ")
		if _, got := mux.Handler(httptest.NewRequest(method, p, nil)); got != pattern {
			t.Errorf("%s matched %q, want %q", path, got, pattern)
		}
	}
}

// TestSessionGateSkipsOnlyUngatedActions: a caller without a grant reaches a module's ungated
// action and nothing else on the session.
func TestSessionGateSkipsOnlyUngatedActions(t *testing.T) {
	ext := extpoints.NewSessions(nil, nil)
	nop := func(http.ResponseWriter, *http.Request, string) {}
	if err := ext.Register("probe", extpoints.Contribution{Declared: []string{"ask-clear", "decomposition", "tags"},
		Actions: map[string]moduleapi.SessionAction{"ask-clear": nop, "decomposition": nop, "tags": nop},
		Ungated: map[string]bool{"ask-clear": true}}); err != nil {
		t.Fatal(err)
	}
	ext.Seal()
	h := &sessionsHandler{deps: &deps{ext: ext}}
	cases := []struct {
		method, verb string
		skips        bool
	}{
		{http.MethodPost, "dismiss-stakeholder", false},
		{http.MethodPost, "ask-clear", true},
		{http.MethodPost, "workstate", false},
		{http.MethodPost, "tags", false},
		{http.MethodGet, "dismiss-stakeholder", false},
		{http.MethodPost, "dismiss-question", false},
		{http.MethodPost, "decomposition", false},
		{http.MethodPost, "dismiss-blocked", false},
		{http.MethodPost, "prompt", false},
		{http.MethodGet, "", false},
	}
	for _, tc := range cases {
		r := httptest.NewRequest(tc.method, "/api/sessions/ves-abc123/"+tc.verb, nil)
		if got := h.gateSkips(r, tc.verb); got != tc.skips {
			t.Errorf("%s %q: gateSkips = %v, want %v", tc.method, tc.verb, got, tc.skips)
		}
	}
}

// TestViewerMayOnlyRead: a viewer reads and keeps their own unread state and list, and sends
// nothing that reaches the agent or the chat itself.
func TestViewerMayOnlyRead(t *testing.T) {
	cases := []struct {
		method, verb string
		may          bool
	}{
		{http.MethodGet, "messages", true},
		{http.MethodHead, "", true},
		{http.MethodPost, "read", true},
		{http.MethodDelete, "list", true},
		{http.MethodPost, "fork", false},
		{http.MethodPost, "rewind", false},
		{http.MethodPost, "shares", false},
		{http.MethodPut, "visibility", false},
		{http.MethodPatch, "", false},
		{http.MethodPost, "", false},
	}
	for _, tc := range cases {
		r := httptest.NewRequest(tc.method, "/api/chats/session-abc123/"+tc.verb, nil)
		if got := viewerMay(r, tc.verb); got != tc.may {
			t.Errorf("%s %q: viewerMay = %v, want %v", tc.method, tc.verb, got, tc.may)
		}
	}
}

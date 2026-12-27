package web

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/RapidataAI/poseidon-core/gateway/internal/chatstore"
)

// streamKeyFor must agree with the ingestion side (ChatStreamHandler) on the hub
// key: an extra chat on a vessel streams under its per-chat session key, a chat
// that owns its vessel under the vessel name, and a chat with no addressable host
// stays unstreamable ("").
func TestStreamKeyFor(t *testing.T) {
	cases := []struct {
		name        string
		source      string
		externalKey string
		hostVessel  string
		want        string
	}{
		{"keyed chat keys on its session key", chatstore.SourceDashboard, "cht_deadbeef012345", "session-abc123", "cht_deadbeef012345"},
		{"plain chat keys on its vessel name", chatstore.SourceDashboard, "session-abc123", "", "session-abc123"},
		{"a channel chat is not streamable", "chat_app", "spaces/A|threads/B", "", ""},
		{"empty external key is not streamable", chatstore.SourceDashboard, "", "", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			host, sessionKey := chatstore.ResolveTarget(tc.source, tc.externalKey, tc.hostVessel)
			if got := streamKeyFor(host, sessionKey); got != tc.want {
				t.Fatalf("streamKeyFor(%q,%q) = %q, want %q", host, sessionKey, got, tc.want)
			}
		})
	}
}

// displayHost must land on the vessel the chat webhook created for the thread,
// or the dashboard's terminal link points at a pod that doesn't exist.
func TestDisplayHost(t *testing.T) {
	cases := []struct {
		name, source, vessel, want string
	}{
		{"a channel chat names its vessel", "chat_app", "t-0123456789abcd", "t-0123456789abcd"},
		{"another channel's chat names its vessel", "slack", "ves-14xv70axgn5cti", "ves-14xv70axgn5cti"},
		{"dashboard chat answers through Vessel instead", chatstore.SourceDashboard, "session-abc123", ""},
	}
	for _, tc := range cases {
		if got := displayHost(tc.source, tc.vessel); got != tc.want {
			t.Errorf("%s: displayHost(%q, %q) = %q, want %q", tc.name, tc.source, tc.vessel, got, tc.want)
		}
	}
}

func TestMessagePageParams(t *testing.T) {
	cases := []struct {
		name       string
		query      string
		wantLimit  int32
		wantBefore int64
		wantOK     bool
	}{
		{name: "no params means the full transcript", query: "", wantLimit: 0, wantBefore: 0, wantOK: true},
		{name: "limit alone is the tail page", query: "?limit=50", wantLimit: 50, wantOK: true},
		{name: "limit + before is one page back", query: "?limit=50&before=120", wantLimit: 50, wantBefore: 120, wantOK: true},
		{name: "limit is capped", query: "?limit=100000", wantLimit: maxMessagePage, wantOK: true},
		{name: "blank values fall back to the full read", query: "?limit=&before=", wantOK: true},
		{name: "negative limit is a client error", query: "?limit=-1"},
		{name: "negative cursor is a client error", query: "?before=-1"},
		{name: "non-numeric limit is a client error", query: "?limit=all"},
		{name: "non-numeric cursor is a client error", query: "?before=latest"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := httptest.NewRequest(http.MethodGet, "/api/chats/abc/messages"+tc.query, nil)
			limit, before, ok := messagePageParams(r)
			if ok != tc.wantOK {
				t.Fatalf("ok = %v, want %v", ok, tc.wantOK)
			}
			if !ok {
				return
			}
			if limit != tc.wantLimit || before != tc.wantBefore {
				t.Fatalf("limit=%d before=%d, want limit=%d before=%d", limit, before, tc.wantLimit, tc.wantBefore)
			}
		})
	}
}

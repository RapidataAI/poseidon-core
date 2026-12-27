package web

import (
	"testing"

	"github.com/RapidataAI/poseidon-core/gateway/internal/chatstore"
)

func TestChatTarget(t *testing.T) {
	const thread = "spaces/ROOM|spaces/ROOM/threads/T"
	cases := []struct {
		name, source, key, host string
		detached                bool
		wantVessel, wantKey     string
	}{
		{"attached channel chat is read-only", "chat_app", thread, "session-room", false, "", ""},
		{"detached channel chat sends to its vessel", "chat_app", thread, "session-room", true, "session-room", ""},
		{"detached chat of another channel sends to its vessel", "slack", "C1|1700.1", "session-slack", true, "session-slack", ""},
		{"dashboard chat resolves its key", chatstore.SourceDashboard, "session-abc", "", true, "session-abc", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if v, k := chatTarget(tc.source, tc.key, tc.host, tc.detached); v != tc.wantVessel || k != tc.wantKey {
				t.Fatalf("chatTarget = (%q, %q), want (%q, %q)", v, k, tc.wantVessel, tc.wantKey)
			}
		})
	}
}

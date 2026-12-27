package chatsession

import "testing"

func TestChatIDOfKey(t *testing.T) {
	const id, key = "9f42b374-d034-457d-b877-4b72684f9d37", "chat-9f42b374d034457db8774b72684f9d37"
	if got, ok := ChatIDOfKey(key); !ok || got != id {
		t.Fatalf("ChatIDOfKey(%q) = %q, %v", key, got, ok)
	}
	for _, other := range []string{"chat-0123456789ab", "session-abc", "cht_1ZGhMK8Ky9Pf34", "chat-9F42B374D034457DB8774B72684F9D37", ""} {
		if _, ok := ChatIDOfKey(other); ok {
			t.Errorf("ChatIDOfKey(%q) decoded a chat id", other)
		}
	}
}

// Package chatsession holds the shared identifiers for dashboard-originated chat
// sessions. A vessel can host several chats as distinct sessions (each its own
// tmux session + working dir); these constants let the gateway's web
// create/read path and internal/vessel agree on the chat-origin annotations
// without importing each other.
package chatsession

import "strings"

// DashboardChatSpace stands in for a channel's space on a dashboard chat: as a chat-space annotation it
// trips the operator's reply tailer and routes replies down the dashboard SSE branch.
const DashboardChatSpace = "dashboard"

// ChatSpaceAnnotation is the Vessel annotation naming a chat-originated session's
// destination: a channel's space for a vessel a chat channel spawned, or
// DashboardChatSpace for a dashboard-spawned chat. Shared so the web create-path
// and the operator's tailer gate agree on the key.
const ChatSpaceAnnotation = "poseidon.codes/chat-space"

// ChatThreadAnnotation names the channel's thread inside ChatSpaceAnnotation.
const ChatThreadAnnotation = "poseidon.codes/chat-thread"

// IsConversation reports whether these Vessel annotations mark a session as
// hosting a conversation — a channel thread or a dashboard chat — rather than
// tracked board work. Both chat entry points stamp ChatSpaceAnnotation, so its
// presence is the "this is a chat, not a feature" predicate: such a vessel earns
// a product item only when it does board work (opens a PR, parks a decomposition)
// or a human puts it on the board.
func IsConversation(annotations map[string]string) bool {
	return annotations[ChatSpaceAnnotation] != ""
}

// ChatIDOfKey is the chat id a `chat-<uuid hex>` session key encodes; false for any
// other key, such as a vessel name, a `cht_` id or a random `chat-` key.
func ChatIDOfKey(key string) (string, bool) {
	h, ok := strings.CutPrefix(key, "chat-")
	if !ok || len(h) != 32 || strings.Trim(h, "0123456789abcdef") != "" {
		return "", false
	}
	return h[:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:], true
}

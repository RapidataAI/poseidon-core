package chatsession

import (
	"fmt"
	"strings"
)

// SourceAnnotation and KeyAnnotation name the chat outside the dashboard that a vessel's own
// session runs, as its chats.source and external_key.
const (
	SourceAnnotation = "poseidon.codes/chat-source"
	KeyAnnotation    = "poseidon.codes/chat-key"
)

// UnlabeledSource is the source taken for a vessel stamped before SourceAnnotation existed; chats
// of such vessels are stored under it.
const UnlabeledSource = "google_chat"

// Origin is a chat outside the dashboard: the source its channel claimed and its key there,
// opaque to core.
type Origin struct {
	Source, Key string
}

// Annotations stamps o on a vessel: its source and key, and the key split at its first "|" as the
// chat-space and chat-thread pair the operator streams replies by. It refuses a blank source and
// a key whose first half is empty or the dashboard's space, which cannot ride that pair.
func (o Origin) Annotations() (map[string]string, error) {
	space, thread, _ := strings.Cut(o.Key, "|")
	trimmed := strings.TrimSpace(o.Source)
	if trimmed == "" || trimmed != o.Source || trimmed == DashboardChatSpace {
		return nil, fmt.Errorf("chat key %q has an invalid source %q", o.Key, o.Source)
	}
	if space == "" || space == DashboardChatSpace {
		return nil, fmt.Errorf("chat key %q names no space before its first \"|\", or the dashboard's", o.Key)
	}
	return map[string]string{SourceAnnotation: o.Source, KeyAnnotation: o.Key,
		ChatSpaceAnnotation: space, ChatThreadAnnotation: thread}, nil
}

// ExternalOrigin is the chat outside the dashboard that a chat-space and chat-thread pair name
// on a vessel annotated with ann; ok is false for no chat and for a dashboard one. A vessel
// stamped before KeyAnnotation existed keys it as space + "|" + thread.
func ExternalOrigin(ann map[string]string, space, thread string) (Origin, bool) {
	if space == "" || space == DashboardChatSpace {
		return Origin{}, false
	}
	source := ann[SourceAnnotation]
	if source == DashboardChatSpace {
		return Origin{}, false
	}
	if source == "" {
		source = UnlabeledSource
	}
	key := ann[KeyAnnotation]
	if key == "" || space != ann[ChatSpaceAnnotation] || thread != ann[ChatThreadAnnotation] {
		key = space + "|" + thread
	}
	return Origin{Source: source, Key: key}, true
}

// SessionAnnotationPrefix keys a vessel's per-chat reply routing: one annotation per chat session,
// suffixed with its session key and valued "space|thread".
const SessionAnnotationPrefix = "poseidon.codes/chat-session-"

// SessionPair is the chat-space and chat-thread pair a vessel annotated with ann registered for
// sessionKey; ok is false when none was.
func SessionPair(ann map[string]string, sessionKey string) (space, thread string, ok bool) {
	if sessionKey == "" {
		return "", "", false
	}
	val, present := ann[SessionAnnotationPrefix+sessionKey]
	if !present {
		return "", "", false
	}
	return strings.Cut(val, "|")
}

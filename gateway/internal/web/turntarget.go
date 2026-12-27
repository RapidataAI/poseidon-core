package web

import (
	"net/http"
	"strings"

	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"
)

// turnTarget names the chat a turn action is for; a body without chatId is for the vessel's own chat.
type turnTarget struct {
	ChatID string `json:"chatId,omitempty"`
}

// chatOn resolves t on v to a chat id and its pane; false when v hosts no such chat.
func (t turnTarget) chatOn(v *poseidonv1alpha1.Vessel) (id, pane string, ok bool) {
	if id = strings.TrimSpace(t.ChatID); id == "" {
		id = v.Spec.Chat
	}
	c, ok := v.Chat(id)
	return id, c.Session, ok
}

// writeNoChat answers a turn action for a chat the vessel does not host.
func writeNoChat(w http.ResponseWriter) {
	writeJSONError(w, http.StatusNotFound, "chat_not_found", "this session hosts no such chat")
}

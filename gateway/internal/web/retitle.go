package web

import (
	"errors"
	"log/slog"
	"net/http"
	"strings"

	"github.com/RapidataAI/poseidon-core/gateway/internal/chatstore"
	"github.com/RapidataAI/poseidon-core/gateway/internal/vessel"
	"github.com/RapidataAI/poseidon-core/pkg/secretscrub"
)

// retitleScan is how many trailing messages the digest reads.
const retitleScan = 40

// retitleDigestBudget bounds the digest in runes: it rides the Vessel's status, and a
// six-word title needs the gist of a conversation, not all of it.
const retitleDigestBudget = 6000

// Per-message and opening-request caps inside the budget, in runes.
const (
	retitleMessageMax = 600
	retitleOpeningMax = 1500
)

// retitleChat serves POST /api/chats/{id}/retitle — the chat header's refresh button.
// It queues a digest of the conversation on the chat's host vessel; the in-pod title
// pass turns it into a new title, which lands through /agent/chat/title.
func (h *sessionsHandler) retitleChat(w http.ResponseWriter, r *http.Request, routeID string) {
	ctx := r.Context()
	user, ok := requireUser(w, r)
	if !ok {
		return
	}
	if h.router == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "chat_unavailable", "chat is not available in this deployment")
		return
	}
	rec, ok := h.loadChat(ctx, w, routeID, "chats: retitle lookup failed", "failed to retitle chat", "chat not found")
	if !ok {
		return
	}
	// Author-only, like rename: a title is the owner's label for their own chat.
	if rec.AuthorID != user.ID {
		http.Error(w, "chat not found", http.StatusNotFound)
		return
	}
	name, _ := chatTarget(rec.Source, rec.ExternalKey, rec.Vessel, h.detachedChat(ctx, recordChat(rec)))
	if name == "" || rec.Archived {
		writeJSONError(w, http.StatusConflict, "no_session", "This chat has no live session to retitle.")
		return
	}
	msgs, err := h.chatStore.RecentMessages(ctx, rec.ID, retitleScan)
	if err != nil {
		slog.ErrorContext(ctx, "chats: retitle transcript read failed", "chat", rec.ID, "error", err)
		http.Error(w, "failed to retitle chat", http.StatusInternalServerError)
		return
	}
	digest := retitleDigest(rec.Preview, msgs)
	if digest == "" {
		writeJSONError(w, http.StatusConflict, "empty_chat", "There is nothing in this chat to title yet.")
		return
	}
	if _, ok := h.loadChatVessel(ctx, w, name); !ok {
		return
	}
	if err := h.router.RetitleChat(ctx, name, rec.ID, digest); err != nil {
		if errors.Is(err, vessel.ErrNoChat) {
			writeJSONError(w, http.StatusConflict, "no_session", "This chat has no live session to retitle.")
			return
		}
		slog.ErrorContext(ctx, "chats: enqueue retitle failed", "chat", rec.ID, "vessel", name, "error", err)
		http.Error(w, "failed to retitle chat", http.StatusInternalServerError)
		return
	}
	slog.InfoContext(ctx, "chats: queued retitle", "chat", rec.ID, "vessel", name)
	w.WriteHeader(http.StatusAccepted)
}

// retitleDigest renders what the title pass reads: the opening request, then the
// latest turns that fit the budget, oldest first. Scrubbed, since it rides the CR.
func retitleDigest(opening string, msgs []chatstore.Msg) string {
	var turns []string
	for _, m := range msgs {
		text := strings.TrimSpace(m.Text)
		if text == "" {
			continue
		}
		switch m.Role {
		case chatstore.RoleUser:
			turns = append(turns, "User: "+clipRunes(text, retitleMessageMax))
		case chatstore.RoleAssistant:
			turns = append(turns, "Agent: "+clipRunes(text, retitleMessageMax))
		}
	}
	opening = strings.TrimSpace(opening)
	// A short chat's window already starts at the opening request.
	if len(msgs) > 0 && msgs[0].Role == chatstore.RoleUser && strings.TrimSpace(msgs[0].Text) == opening {
		opening = ""
	}

	var b strings.Builder
	used := 0
	if opening != "" {
		head := "Opening request:\n" + clipRunes(opening, retitleOpeningMax) + "\n\nLatest messages:\n"
		b.WriteString(head)
		used = len([]rune(head))
	}
	first := len(turns)
	for first > 0 {
		n := len([]rune(turns[first-1])) + 1
		if used+n > retitleDigestBudget {
			break
		}
		used += n
		first--
	}
	for _, t := range turns[first:] {
		b.WriteString(t + "\n")
	}
	if first == len(turns) && opening == "" {
		return ""
	}
	return secretscrub.Text(strings.TrimSpace(b.String()))
}

// clipRunes caps s at n runes, marking a cut with an ellipsis.
func clipRunes(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return strings.TrimSpace(string(r[:n])) + "…"
}

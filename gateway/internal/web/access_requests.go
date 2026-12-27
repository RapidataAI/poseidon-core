package web

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"time"

	"github.com/RapidataAI/poseidon-core/gateway/internal/chatstore"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
)

const accessNotifyTimeout = 15 * time.Second

// accessRequestResponse answers POST /api/chats/{id}/access-request. Status is "requested",
// or "granted" when the caller already has access.
type accessRequestResponse struct {
	Status string       `json:"status"`
	Owner  *userSummary `json:"owner,omitempty"`
}

// isAccessRequest is the one /api/chats/{id}/… route gateChat lets a caller without a grant reach.
func isAccessRequest(r *http.Request, sub string) bool {
	return r.Method == http.MethodPost && sub == "access-request"
}

// requestChatAccess serves POST /api/chats/{id}/access-request: the caller, who cannot open
// the chat, asks its author to share it. Asking again is a no-op that notifies no one.
func (h *sessionsHandler) requestChatAccess(w http.ResponseWriter, r *http.Request, routeID string) {
	ctx := r.Context()
	user, ok := requireUser(w, r)
	if !ok {
		return
	}
	rec, ok := h.loadChat(ctx, w, routeID, "access request: chat lookup failed", "failed to request access", "chat not found")
	if !ok {
		return
	}
	if g, err := h.access.Chat(ctx, user.ID, rec); err == nil && g.Writes() {
		writeJSON(w, accessRequestResponse{Status: "granted"})
		return
	}
	created, err := h.chatStore.RequestChatAccess(ctx, rec, user.ID)
	if err != nil {
		slog.ErrorContext(ctx, "access request: record failed", "chat", routeID, "error", err)
		http.Error(w, "failed to request access", http.StatusInternalServerError)
		return
	}
	owner := userSummary{ID: rec.AuthorID, Email: rec.AuthorEmail}
	if p, ok, err := h.chatStore.UserByID(ctx, rec.AuthorID); err == nil && ok {
		owner.Name = p.Name
	}
	if created {
		slog.InfoContext(ctx, "chat access requested", "chat", rec.ID)
		h.notifyAccessRequest(ctx, rec, owner.Email, user.Name, user.Email)
	}
	writeJSON(w, accessRequestResponse{Status: "requested", Owner: &owner})
}

// notifyAccessRequest DMs the author in the background; the Inbox row is the durable copy,
// so a failed DM (they never opened one with the bot) is only logged.
func (h *sessionsHandler) notifyAccessRequest(ctx context.Context, rec chatstore.ChatRecord, ownerEmail, name, email string) {
	if h.accessNotify == nil {
		return
	}
	who := email
	if name != "" {
		who = name + " (" + email + ")"
	}
	title := rec.Title
	if title == "" {
		title = "Untitled chat"
	}
	text := fmt.Sprintf("*%s* asked to open your Poseidon chat “%s”.", who, title)
	if h.publicURL != "" {
		text += fmt.Sprintf(" <%s/inbox|Share it from your Inbox>", h.publicURL)
	}
	notify := h.accessNotify
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), accessNotifyTimeout)
	go func() {
		defer cancel()
		if err := notify(ctx, ownerEmail, text); err != nil {
			slog.WarnContext(ctx, "access request: owner DM failed", "chat", rec.ID, "err", err)
		}
	}()
}

// declineChatAccess serves DELETE /api/chats/{id}/access-request/{user}: the author drops that
// teammate's ask (by users.id) without sharing. Author-only; a non-author or missing chat is a 404.
func (h *sessionsHandler) declineChatAccess(w http.ResponseWriter, r *http.Request, routeID, requesterID string) {
	ctx := r.Context()
	user, ok := requireUser(w, r)
	if !ok {
		return
	}
	ok, err := h.chatStore.DeclineChatAccess(ctx, routeID, user.ID, requesterID)
	if err != nil {
		slog.ErrorContext(ctx, "access request: decline failed", "chat", routeID, "error", err)
		http.Error(w, "failed to decline", http.StatusInternalServerError)
		return
	}
	if !ok {
		http.Error(w, "chat not found", http.StatusNotFound)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// AccessRequestInbox fills the Access requests section of the Inbox.
func AccessRequestInbox(chats *chatstore.Store) moduleapi.InboxSource {
	return accessRequestSource{chats}
}

type accessRequestSource struct{ chats *chatstore.Store }

func (accessRequestSource) Bucket() moduleapi.InboxBucket {
	return moduleapi.AccessRequestInboxBucket()
}

func (s accessRequestSource) Items(ctx context.Context, req moduleapi.InboxRequest) ([]moduleapi.InboxItem, error) {
	reqs, err := s.chats.AccessRequestsForAuthor(ctx, req.Owner)
	if err != nil {
		return nil, err
	}
	items := make([]moduleapi.InboxItem, 0, len(reqs))
	for _, ar := range reqs {
		who := ar.Requester.Name
		if who == "" {
			who = ar.Requester.Email
		}
		items = append(items, moduleapi.InboxItem{
			Kind:      moduleapi.AccessRequestInboxBucket().Kind,
			Title:     ar.ChatTitle,
			Vessel:    ar.VesselName,
			ChatID:    ar.ChatID,
			Author:    ar.Requester.Email,
			AuthorID:  ar.Requester.ID,
			Reason:    who + " asked to open this chat",
			UpdatedAt: moduleapi.InboxTime(ar.At),
		})
	}
	return items, nil
}

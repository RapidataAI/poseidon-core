package web

import (
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strings"

	"github.com/RapidataAI/poseidon-core/gateway/internal/agents"
	"github.com/RapidataAI/poseidon-core/gateway/internal/chatstore"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
)

type forkChatRequest struct {
	Prompt string `json:"prompt,omitempty"`
	// FromSeq cuts the fork after this message; 0 forks the whole conversation.
	FromSeq int64 `json:"fromSeq,omitempty"`
}

// forkChatResponse names the new conversation; Messages is how much transcript it inherited.
type forkChatResponse struct {
	ID         string `json:"id"`
	Title      string `json:"title"`
	Vessel     string `json:"vessel"`
	SessionKey string `json:"sessionKey"`
	ParentID   string `json:"parentId"`
	Messages   int64  `json:"messages"`
	FromSeq    int64  `json:"fromSeq,omitempty"`
}

const forkTitlePrefix = "Fork: "

func forkedTitle(sourceTitle string) string {
	t := strings.TrimSpace(sourceTitle)
	if t == "" {
		return strings.TrimSpace(forkTitlePrefix)
	}
	if strings.HasPrefix(t, forkTitlePrefix) {
		return t
	}
	return forkTitlePrefix + t
}

// forkChat continues a dashboard chat as a sibling session on the SAME vessel and
// disk, nested where the chat it came from is nested. gateChat admits only a grant that writes.
func (h *sessionsHandler) forkChat(w http.ResponseWriter, r *http.Request, routeID string) {
	ctx := r.Context()
	if h.router == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "chat_unavailable", "chat is not available in this deployment")
		return
	}
	user, ok := requireUser(w, r)
	if !ok {
		return
	}
	if !h.rbacAllowed(ctx, moduleapi.CapSpawnVessel) {
		writeJSONError(w, http.StatusForbidden, "forbidden", "your account is not permitted to start a chat")
		return
	}

	var req forkChatRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil && !errors.Is(err, io.EOF) {
		writeJSONError(w, http.StatusBadRequest, "bad_request", "invalid JSON body")
		return
	}

	rec, ok := h.loadChat(ctx, w, routeID, "fork: authorize failed", "failed to load chat", "chat not found")
	if !ok {
		return
	}

	host, sourceKey := chatstore.ResolveTarget(rec.Source, rec.ExternalKey, rec.Vessel)
	if host == "" {
		writeJSONError(w, http.StatusConflict, "not_forkable",
			"this conversation has no live session to fork — only dashboard chats can be forked")
		return
	}
	v, okVessel := h.loadChatVessel(ctx, w, host)
	if !okVessel {
		return
	}
	if !agents.Forks(string(v.Spec.Harness)) {
		writeJSONError(w, http.StatusConflict, "not_forkable", "this session's harness cannot fork a chat")
		return
	}

	anchor := ""
	if req.FromSeq > 0 {
		a, found, err := h.chatStore.MessageAnchor(ctx, rec.ID, req.FromSeq)
		if err != nil {
			slog.ErrorContext(ctx, "fork: resolve anchor failed", "chat", rec.ID, "seq", req.FromSeq, "error", err)
			http.Error(w, "failed to fork chat", http.StatusInternalServerError)
			return
		}
		if !found {
			writeJSONError(w, http.StatusNotFound, "no_such_message", "that message is not in this conversation")
			return
		}
		if a == "" {
			writeJSONError(w, http.StatusConflict, "not_anchored",
				"this message can't be forked from — fork the whole conversation instead")
			return
		}
		anchor = a
	}

	authorID := user.ID

	sessionKey, err := h.router.NewForkChat(ctx, host, sourceKey, anchor)
	if err != nil {
		slog.ErrorContext(ctx, "fork: open session failed", "vessel", host, "source", sourceKey, "error", err)
		http.Error(w, "failed to fork chat", http.StatusInternalServerError)
		return
	}

	title := forkedTitle(rec.Title)
	forkID, err := h.chatStore.EnsureChatOnVessel(ctx, authorID, chatstore.SourceDashboard, sessionKey, host, title)
	if err != nil {
		slog.ErrorContext(ctx, "fork: create chat row failed", "vessel", host, "session", sessionKey, "error", err)
		http.Error(w, "failed to fork chat", http.StatusInternalServerError)
		return
	}
	if rec.ParentChatID != "" {
		if err := h.chatStore.SetChatParent(ctx, forkID, rec.ParentChatID); err != nil {
			slog.WarnContext(ctx, "fork: link parent failed", "chat", forkID, "parent", rec.ParentChatID, "error", err)
		}
	}
	copied, err := h.chatStore.CopyHistory(ctx, rec.ID, forkID, req.FromSeq)
	if err != nil {
		slog.WarnContext(ctx, "fork: copy transcript failed", "chat", forkID, "source", rec.ID, "error", err)
	}

	if prompt := strings.TrimSpace(req.Prompt); prompt != "" {
		if err := h.router.EnqueueChatPrompt(ctx, host, sessionKey, prompt, "web", nil); err != nil {
			slog.ErrorContext(ctx, "fork: enqueue first prompt failed", "vessel", host, "session", sessionKey, "error", err)
			http.Error(w, "failed to send the first message", http.StatusInternalServerError)
			return
		}
		h.recordDashboardPrompt(ctx, r, sessionKey, host, prompt, nil)
		h.publishBooting(sessionKey)
	}

	slog.InfoContext(ctx, "fork: forked chat", "source", rec.ID, "chat", forkID,
		"vessel", host, "from_session", sourceKey, "session", sessionKey, "from_seq", req.FromSeq, "anchor", anchor, "messages", copied)
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusCreated)
	json.NewEncoder(w).Encode(forkChatResponse{
		ID:         forkID,
		Title:      title,
		Vessel:     host,
		SessionKey: sessionKey,
		ParentID:   rec.ParentChatID,
		Messages:   copied,
		FromSeq:    req.FromSeq,
	})
}

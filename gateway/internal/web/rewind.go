package web

import (
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"

	"github.com/RapidataAI/poseidon-core/gateway/internal/agents"
	"github.com/RapidataAI/poseidon-core/gateway/internal/chatstore"
)

type rewindChatRequest struct {
	// Seq is the user message to rewind to; it and everything after it are dropped.
	Seq int64 `json:"seq"`
}

type rewindChatResponse struct {
	Rewound int64 `json:"rewound"`
}

// rewindChat drops one of the caller's messages and everything after it, and restarts
// the agent from just before it on the next delivery. Files on disk are NOT rewound.
func (h *sessionsHandler) rewindChat(w http.ResponseWriter, r *http.Request, routeID string) {
	ctx := r.Context()
	if h.router == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "chat_unavailable", "chat is not available in this deployment")
		return
	}
	if _, ok := requireUser(w, r); !ok {
		return
	}
	var req rewindChatRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil && !errors.Is(err, io.EOF) {
		writeJSONError(w, http.StatusBadRequest, "bad_request", "invalid JSON body")
		return
	}
	if req.Seq <= 0 {
		writeJSONError(w, http.StatusBadRequest, "bad_request", "seq is required")
		return
	}

	rec, ok := h.loadChat(ctx, w, routeID, "rewind: authorize failed", "failed to load chat", "chat not found")
	if !ok {
		return
	}
	host, _ := chatstore.ResolveTarget(rec.Source, rec.ExternalKey, rec.Vessel)
	if host == "" {
		writeJSONError(w, http.StatusConflict, "not_rewindable", "only dashboard chats can be rewound")
		return
	}
	v, okVessel := h.loadChatVessel(ctx, w, host)
	if !okVessel {
		return
	}
	if !agents.Rewinds(string(v.Spec.Harness)) {
		writeJSONError(w, http.StatusConflict, "not_rewindable", "this session's harness cannot rewind a chat")
		return
	}
	if _, ok := v.Chat(rec.ID); !ok {
		writeJSONError(w, http.StatusConflict, "not_rewindable", "this chat no longer runs on its session")
		return
	}
	if v.ChatTurnInFlight(rec.ID) {
		writeJSONError(w, http.StatusConflict, "busy", "the agent is mid-turn — stop it first, then retry")
		return
	}

	role, anchor, found, err := h.chatStore.RewindTarget(ctx, rec.ID, req.Seq)
	if err != nil {
		slog.ErrorContext(ctx, "rewind: resolve target failed", "chat", rec.ID, "seq", req.Seq, "error", err)
		http.Error(w, "failed to rewind chat", http.StatusInternalServerError)
		return
	}
	if !found {
		writeJSONError(w, http.StatusNotFound, "no_such_message", "that message is not in this conversation")
		return
	}
	if role != chatstore.RoleUser {
		writeJSONError(w, http.StatusConflict, "not_rewindable", "only your own messages can be retried")
		return
	}

	// The agent side first: a recorded rewind with an intact transcript only costs a
	// restart, while hidden messages with an unrewound agent would desync the two.
	if err := h.router.RewindChat(ctx, host, rec.ID, anchor); err != nil {
		slog.ErrorContext(ctx, "rewind: record on vessel failed", "vessel", host, "chat", rec.ID, "error", err)
		http.Error(w, "failed to rewind chat", http.StatusInternalServerError)
		return
	}
	n, err := h.chatStore.RewindMessages(ctx, rec.ID, req.Seq)
	if err != nil {
		slog.ErrorContext(ctx, "rewind: hide messages failed", "chat", rec.ID, "seq", req.Seq, "error", err)
		http.Error(w, "failed to rewind chat", http.StatusInternalServerError)
		return
	}
	slog.InfoContext(ctx, "rewind: rewound chat", "chat", rec.ID, "vessel", host,
		"seq", req.Seq, "anchor", anchor, "rewound", n)
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(rewindChatResponse{Rewound: n})
}

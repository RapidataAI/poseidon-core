package web

import (
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"

	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"
	"github.com/RapidataAI/poseidon-core/gateway/internal/vessel"
	"github.com/RapidataAI/poseidon-core/pkg/vesselspec"
)

// effortRequest is the body for POST /api/sessions/{id}/effort: change the
// reasoning effort of an existing chat.
type effortRequest struct {
	// Effort is the new level, or "" to follow the launch default. Validated
	// against the ladder — the harness only warns on a bad --effort and runs anyway.
	Effort string `json:"effort"`
	turnTarget
}

// handleSetEffort changes the reasoning effort of an existing chat, recording
// Status.SessionEfforts[sessionKey] the way handleSetModel records a model.
// The operator applies it on the chat's next prompt delivery, so the change
// takes over from the next message and survives sleep/wake.
func (h *sessionsHandler) handleSetEffort(w http.ResponseWriter, r *http.Request, name string) {
	ctx := r.Context()
	if h.router == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "chat_unavailable", "chat is not available in this deployment")
		return
	}

	var req effortRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "bad_request", "invalid JSON body")
		return
	}
	effort, err := vesselspec.ParseEffort(req.Effort)
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	// Scope + existence check: an effort change only makes sense for a cli-mode chat.
	v, ok := h.loadChatVessel(ctx, w, name)
	if !ok {
		return
	}
	chat, pane, ok := req.chatOn(v)
	if !ok {
		writeNoChat(w)
		return
	}
	if err := h.router.SetChatEffort(ctx, name, chat, effort); errors.Is(err, vessel.ErrNoChat) {
		writeNoChat(w)
		return
	} else if err != nil {
		slog.ErrorContext(ctx, "chat: set effort failed", "name", name, "chat", chat, "effort", effort, "error", err)
		http.Error(w, "failed to set effort", http.StatusInternalServerError)
		return
	}

	h.noteTurnChat(ctx, r, v, pane, effortChangeNote(effort))

	slog.InfoContext(ctx, "chat: effort changed", "name", name, "chat", chat, "effort", effort)
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusAccepted)
	json.NewEncoder(w).Encode(map[string]string{"effort": string(effort)})
}

// effortChangeNote is the transcript line for an effort change. The "applies
// from your next message" clause sets the expectation that it isn't instant.
func effortChangeNote(effort poseidonv1alpha1.VesselEffort) string {
	if effort == "" {
		return "Reasoning effort reset to the default — applies from your next message."
	}
	return "Reasoning effort changed to " + string(effort) + " — applies from your next message."
}

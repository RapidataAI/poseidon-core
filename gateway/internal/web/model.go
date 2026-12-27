package web

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strings"

	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"
	"github.com/RapidataAI/poseidon-core/gateway/internal/auth"
	"github.com/RapidataAI/poseidon-core/gateway/internal/chatstore"
	"github.com/RapidataAI/poseidon-core/gateway/internal/vessel"
)

// modelRequest is the body for POST /api/sessions/{id}/model: change the model of an existing chat.
type modelRequest struct {
	// Model is the new model id, or "" to follow
	// the launch default. Forwarded to the agent verbatim — not validated against a
	// known list here, matching Spec.Model's policy, so a newly-released id works
	// before this code knows about it.
	Model string `json:"model"`
	turnTarget
}

// handleSetModel changes the model of an existing chat. It records the
// per-chat override on the vessel's status (Status.SessionModels[sessionKey]);
// the operator applies it lazily on the chat's next prompt delivery — writing the
// on-PVC .poseidon-model file and relaunching only that tmux session's agent
// on the new model — so the change takes over from the next prompt,
// survives sleep/wake, and never touches a sibling chat in a shared vessel.
//
// It deliberately does NOT patch Spec.Model: that drives the pod's POSEIDON_MODEL
// env at build time, so changing it could churn the pod, and the per-session file
// (not the spec) is the launch source of truth once a chat exists.
func (h *sessionsHandler) handleSetModel(w http.ResponseWriter, r *http.Request, name string) {
	ctx := r.Context()
	if h.router == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "chat_unavailable", "chat is not available in this deployment")
		return
	}

	var req modelRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "bad_request", "invalid JSON body")
		return
	}
	model := strings.TrimSpace(req.Model)

	// Scope + existence check: model change only makes sense for a cli-mode chat.
	v, ok := h.loadChatVessel(ctx, w, name)
	if !ok {
		return
	}
	if se := h.agents.Check(vesselSelection(v, model)); se != nil {
		writeJSONError(w, se.Status, se.Code, se.Message)
		return
	}

	chat, pane, ok := req.chatOn(v)
	if !ok {
		writeNoChat(w)
		return
	}
	if err := h.router.SetChatModel(ctx, name, chat, model); errors.Is(err, vessel.ErrNoChat) {
		writeNoChat(w)
		return
	} else if err != nil {
		slog.ErrorContext(ctx, "chat: set model failed", "name", name, "chat", chat, "model", model, "error", err)
		http.Error(w, "failed to set model", http.StatusInternalServerError)
		return
	}

	// Make the change visible in the conversation itself: a system note in the
	// transcript so the user sees the switch happened and — since it isn't instant —
	// when it takes effect. Best-effort; the picker also confirms client-side, so the change is never silent.
	h.noteTurnChat(ctx, r, v, pane, modelChangeNote(model))

	slog.InfoContext(ctx, "chat: model changed", "name", name, "chat", chat, "model", model)
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusAccepted)
	json.NewEncoder(w).Encode(map[string]string{"model": model})
}

// modelChangeNote is the human-readable transcript line for a model change. An
// empty model is a reset to the launch default. The "applies from your next
// message" clause sets the expectation that the switch isn't instant — the new
// model takes over when the chat's next prompt relaunches its session.
func modelChangeNote(model string) string {
	if model == "" {
		return "Model reset to the default — applies from your next message."
	}
	return "Model changed to " + model + " — applies from your next message."
}

// noteTurnChat appends a system note to the chat in pane on v: the chat outside the dashboard its
// base pane runs, if any, else the dashboard chat keyed by pane or vessel.
func (h *sessionsHandler) noteTurnChat(ctx context.Context, r *http.Request, v *poseidonv1alpha1.Vessel, pane, text string) {
	user := auth.UserFromContext(r.Context())
	if user == nil {
		return
	}
	source, key, chatID, _, err := h.resolveTurnChat(ctx, v, pane)
	if err == nil && chatID == "" {
		vesselName := ""
		if source == chatstore.SourceDashboard {
			vesselName = v.Name
		}
		chatID, err = h.chatStore.EnsureChatOnVessel(ctx, user.ID, source, key, vesselName, "")
	}
	if err != nil {
		slog.WarnContext(ctx, "chat: note — ensure chat failed", "error", err)
		return
	}
	if _, err := h.chatStore.AppendText(ctx, chatID, chatstore.RoleSystem, user.ID, text); err != nil {
		slog.WarnContext(ctx, "chat: note — append failed", "error", err)
	}
}

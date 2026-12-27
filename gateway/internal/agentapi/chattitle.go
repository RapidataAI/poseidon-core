package agentapi

import (
	"cmp"
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"strings"

	"sigs.k8s.io/controller-runtime/pkg/client"

	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"
	"github.com/RapidataAI/poseidon-core/gateway/internal/chatstore"
	"github.com/RapidataAI/poseidon-core/gateway/internal/vessel"
	"github.com/RapidataAI/poseidon-core/pkg/chatsession"
	"github.com/RapidataAI/poseidon-core/pkg/secretscrub"
)

// maxChatTitle bounds a pod-supplied title before it is persisted, so neither a
// dashboard chat row nor a Vessel's status.summary can blow out the label it
// renders into.
const maxChatTitle = 80

// chatTitler is the slice of *chatstore.Store this handler needs: resolve a
// keyed chat session row from its per-chat session key and stamp its summarized title.
// An interface so the package stays testable; *chatstore.Store satisfies it.
type chatTitler interface {
	ChatIDBySourceKey(ctx context.Context, source, externalKey string) (string, error)
	SetTitle(ctx context.Context, chatID, title string) error
	ReplaceTitle(ctx context.Context, chatID, title string) error
	SetTitleIfUnset(ctx context.Context, source, externalKey, title string) (bool, error)
}

// ChatTitleHandler persists a short, model-generated title for one conversation
// in the calling pod. Both kinds of conversation are titled by the same in-pod
// title pass (vessel/poseidon-chat-title.sh) and land here, exactly as the
// stream/question callbacks do:
//
//   - a per-chat session of a multi-session pod, keyed by its session key —
//     it is a session inside a shared pod rather than its own Vessel, so its
//     label would otherwise stay the truncated first message (see
//     chatstore.SummaryLabel's fallback);
//   - the pod's default session, which arrives with no session key and
//     is the vessel itself — stored on the Vessel as status.summary, which the
//     Board, the inbox and the wake page all render.
//
// Titling from inside the agent's own pod is what lets the pass read the
// prompt's attachments (the bytes are already on that filesystem), and it is why
// there is no second pod per vessel to provision.
type ChatTitleHandler struct {
	ChatStore chatTitler
	// Router carries the K8s client used to stamp status.summary for the
	// no-session-key (vessel-level) case. Nil disables just that branch.
	Router *vessel.Router
}

// ChatTitleRequest is the JSON body the in-pod title pass POSTs. SessionKey is
// the per-chat key (chat-<hex>) the chat row is recorded under, or empty for the
// pod's default session (the vessel itself); Title is the already-sanitized label.
type ChatTitleRequest struct {
	SessionKey string `json:"sessionKey"`
	Title      string `json:"title"`
	// Replace marks a retitle a human asked for, which overwrites the current label;
	// the opening-prompt pass never sets it.
	Replace bool `json:"replace,omitempty"`
}

// HandleSetTitle implements POST /agent/chat/title. Best-effort by design: a
// missing chat row (e.g. a channel-origin chat, titled in its thread) or a
// vessel that already carries a summary is acked with 204
// so the pod's fire-and-forget caller doesn't retry-spam.
func (h *ChatTitleHandler) HandleSetTitle(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	v := VesselFromContext(r.Context())
	if v == nil {
		http.Error(w, "unauthenticated", http.StatusUnauthorized)
		return
	}

	var req ChatTitleRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "bad json body: "+err.Error(), http.StatusBadRequest)
		return
	}
	title := normalizeChatTitle(req.Title)
	if title == "" {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if req.Replace {
		h.replaceTitle(w, r, v, strings.TrimSpace(req.SessionKey), title)
		return
	}
	if strings.TrimSpace(req.SessionKey) == "" {
		h.setVesselSummary(w, r, v, title)
		return
	}
	if h.ChatStore == nil {
		w.WriteHeader(http.StatusNoContent)
		return
	}

	ctx := r.Context()
	key, ok := dashboardSessionKey(ctx, v, strings.TrimSpace(req.SessionKey))
	if !ok {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	chatID, err := h.ChatStore.ChatIDBySourceKey(ctx, chatstore.SourceDashboard, key)
	if err != nil {
		slog.WarnContext(ctx, "chat title: resolve chat failed", "vessel", v.Name, "session", req.SessionKey, "error", err)
		http.Error(w, "resolve chat failed", http.StatusInternalServerError)
		return
	}
	if chatID == "" {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if err := h.ChatStore.SetTitle(ctx, chatID, title); err != nil {
		slog.WarnContext(ctx, "chat title: set failed", "vessel", v.Name, "chat", chatID, "error", err)
		http.Error(w, "set title failed", http.StatusInternalServerError)
		return
	}
	slog.InfoContext(ctx, "chat title: set", "vessel", v.Name, "session", req.SessionKey, "title", title)
	w.WriteHeader(http.StatusNoContent)
}

// setVesselSummary stamps a default-session title onto the Vessel as
// status.summary. First write wins: the pass is best-effort and re-runnable, and
// a label that has been shown to humans is worth more than a marginally better
// second guess. A vessel that already has one is acked 204 rather than patched.
func (h *ChatTitleHandler) setVesselSummary(w http.ResponseWriter, r *http.Request, v *poseidonv1alpha1.Vessel, title string) {
	h.titleVesselChat(r.Context(), v, cmp.Or(v.Status.Summary, title))
	if h.Router == nil || h.Router.K8s == nil || v.Status.Summary != "" {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	patched := v.DeepCopy()
	patched.Status.Summary = title
	if err := h.Router.K8s.Status().Patch(r.Context(), patched, client.MergeFrom(v)); err != nil {
		slog.WarnContext(r.Context(), "chat title: patch vessel summary failed", "vessel", v.Name, "error", err)
		http.Error(w, "set summary failed", http.StatusInternalServerError)
		return
	}
	slog.InfoContext(r.Context(), "chat title: vessel summary set", "vessel", v.Name, "title", title)
	w.WriteHeader(http.StatusNoContent)
}

// titleVesselChat copies a vessel's title onto its own chat row while that row has
// none: the sidebar reads only the row, because a chat's vessel is not on /api/sessions.
func (h *ChatTitleHandler) titleVesselChat(ctx context.Context, v *poseidonv1alpha1.Vessel, title string) {
	if h.ChatStore == nil {
		return
	}
	source, externalKey, ok := chatSourceKey(v, "")
	if !ok {
		return
	}
	if _, err := h.ChatStore.SetTitleIfUnset(ctx, source, externalKey, title); err != nil {
		slog.WarnContext(ctx, "chat title: set vessel chat title failed", "vessel", v.Name, "error", err)
	}
}

// replaceTitle lands a requested retitle. It can overwrite a human's label, so it only
// reaches the calling pod's own dashboard chats.
func (h *ChatTitleHandler) replaceTitle(w http.ResponseWriter, r *http.Request, v *poseidonv1alpha1.Vessel, sessionKey, title string) {
	ctx := r.Context()
	externalKey := sessionKey
	if sessionKey == "" {
		// The default session is the vessel: its chat row is keyed by the vessel name.
		externalKey = v.Name
		if h.Router != nil && h.Router.K8s != nil && v.Status.Summary != title {
			patched := v.DeepCopy()
			patched.Status.Summary = title
			if err := h.Router.K8s.Status().Patch(ctx, patched, client.MergeFrom(v)); err != nil {
				slog.WarnContext(ctx, "chat retitle: patch vessel summary failed", "vessel", v.Name, "error", err)
				http.Error(w, "set summary failed", http.StatusInternalServerError)
				return
			}
		}
	} else if space, _, ok := vessel.ChatSessionThread(v, sessionKey); !ok || space != chatsession.DashboardChatSpace {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if h.ChatStore == nil {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	chatID, err := h.ChatStore.ChatIDBySourceKey(ctx, chatstore.SourceDashboard, externalKey)
	if err != nil {
		slog.WarnContext(ctx, "chat retitle: resolve chat failed", "vessel", v.Name, "session", sessionKey, "error", err)
		http.Error(w, "resolve chat failed", http.StatusInternalServerError)
		return
	}
	if chatID != "" {
		if err := h.ChatStore.ReplaceTitle(ctx, chatID, title); err != nil {
			slog.WarnContext(ctx, "chat retitle: set failed", "vessel", v.Name, "chat", chatID, "error", err)
			http.Error(w, "set title failed", http.StatusInternalServerError)
			return
		}
	}
	slog.InfoContext(ctx, "chat retitle: set", "vessel", v.Name, "session", sessionKey, "title", title)
	w.WriteHeader(http.StatusNoContent)
}

// normalizeChatTitle trims, strips wrapping quotes + trailing punctuation, caps
// length, and scrubs credentials. The pod sanitizes too, but a title is derived
// from a prompt another agent may have written while printing its own
// environment, and it ends up in gateway logs, the Vessel status, and every
// dashboard surface — so the redaction happens here, at the one door all of it
// comes through.
func normalizeChatTitle(raw string) string {
	s := secretscrub.Text(strings.TrimSpace(raw))
	for len(s) >= 2 && (s[0] == '"' || s[0] == '\'') && s[len(s)-1] == s[0] {
		s = strings.TrimSpace(s[1 : len(s)-1])
	}
	s = strings.TrimRight(s, ".!?,;:")
	s = strings.TrimSpace(s)
	if len(s) > maxChatTitle {
		s = strings.TrimSpace(s[:maxChatTitle])
	}
	return s
}

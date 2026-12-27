package agentapi

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	kerrors "k8s.io/apimachinery/pkg/api/errors"
	"sigs.k8s.io/controller-runtime/pkg/client"

	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"
	"github.com/RapidataAI/poseidon-core/gateway/internal/chatstore"
	"github.com/RapidataAI/poseidon-core/pkg/sharedpolicy"
)

// defaultTranscriptLimit / maxTranscriptLimit bound one read, newest-last: a post-mortem wants the
// tail, so an unbounded default spends the reader's context on the opening turns.
const (
	defaultTranscriptLimit = 100
	maxTranscriptLimit     = 1000
)

// maxTranscriptMessageText caps one returned message so a pathological tool dump can't blow up the response.
const maxTranscriptMessageText = 32 * 1024

// TranscriptHandler serves GET /agent/session/{id}/transcript: a recorded chat the caller's owner owns,
// or may open in the dashboard by a share or org visibility. Anything else answers 404, never 403.
type TranscriptHandler struct {
	K8s       client.Client
	Namespace string
	// Chats supplies the recorded messages; nil reads as an empty transcript.
	Chats transcriptReader
	// Grant is whether userID may open rec, as the dashboard's chat gate decides; nil admits only the vessel's owner.
	Grant func(ctx context.Context, userID string, rec chatstore.ChatRecord) (bool, error)
}

// transcriptReader is the slice of *chatstore.Store this handler needs.
type transcriptReader interface {
	ChatBySourceKey(ctx context.Context, source, externalKey string) (chatstore.ChatRecord, bool, error)
	ChatByRouteID(ctx context.Context, routeID string) (chatstore.ChatRecord, bool, error)
	Messages(ctx context.Context, chatID string) ([]chatstore.Msg, error)
}

// TranscriptMessage is one recorded turn; the author fields are set on human turns only.
type TranscriptMessage struct {
	Role        string    `json:"role"`
	Text        string    `json:"text"`
	Seq         int64     `json:"seq"`
	CreatedAt   time.Time `json:"createdAt"`
	AuthorEmail string    `json:"authorEmail,omitempty"`
	AuthorName  string    `json:"authorName,omitempty"`
	Origin      string    `json:"origin,omitempty"`
	Truncated   bool      `json:"truncated,omitempty"`
}

// TranscriptResponse is a successful read. The turn-state fields mirror the vessel's status and are
// empty once the vessel is gone.
type TranscriptResponse struct {
	Vessel     string `json:"vessel"`
	OwnerEmail string `json:"ownerEmail,omitempty"`
	Phase      string `json:"phase,omitempty"`
	// Why the pod failed while Phase is Failed, e.g. "Evicted: memory" (VesselStatus.FailureReason).
	FailureReason string `json:"failureReason,omitempty"`
	Activity      string `json:"activity,omitempty"`
	// How the vessel's last turn ended, and the error text when it ended on one (VesselStatus.LastTurnReason).
	LastTurnReason  string     `json:"lastTurnReason,omitempty"`
	LastTurnDetail  string     `json:"lastTurnDetail,omitempty"`
	LastTurnEndedAt *time.Time `json:"lastTurnEndedAt,omitempty"`
	// Returned < Total means the limit trimmed older turns.
	Returned int                 `json:"returned"`
	Total    int                 `json:"total"`
	Messages []TranscriptMessage `json:"messages"`
}

// HandleTranscript implements GET /agent/session/{id}/transcript. {id} is a vessel name or the id in a
// dashboard /chat/{id} link; sessionKey picks a chat on a multi-session vessel, and limit caps the read.
func (h *TranscriptHandler) HandleTranscript(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	caller := VesselFromContext(r.Context())
	if caller == nil {
		http.Error(w, "unauthenticated", http.StatusUnauthorized)
		return
	}

	id, ok := transcriptTarget(r.URL.Path)
	if !ok {
		http.Error(w, "expected /agent/session/{id}/transcript", http.StatusNotFound)
		return
	}

	target, err := h.resolve(r.Context(), caller, id, strings.TrimSpace(r.URL.Query().Get("sessionKey")))
	if err != nil {
		slog.ErrorContext(r.Context(), "transcript: resolve failed", "caller", caller.Name, "target", id, "error", err)
		http.Error(w, "failed to load transcript", http.StatusInternalServerError)
		return
	}
	if target == nil {
		http.Error(w, "session not found", http.StatusNotFound)
		return
	}

	limit := defaultTranscriptLimit
	if raw := strings.TrimSpace(r.URL.Query().Get("limit")); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n <= 0 {
			http.Error(w, "limit must be a positive integer", http.StatusBadRequest)
			return
		}
		limit = min(n, maxTranscriptLimit)
	}

	msgs, total, err := h.messages(r.Context(), target, limit)
	if err != nil {
		slog.ErrorContext(r.Context(), "transcript: load failed", "caller", caller.Name, "target", id, "error", err)
		http.Error(w, "failed to load transcript", http.StatusInternalServerError)
		return
	}

	resp := TranscriptResponse{
		Vessel:     target.chat.Vessel,
		OwnerEmail: target.chat.AuthorEmail,
		Returned:   len(msgs),
		Total:      total,
		Messages:   msgs,
	}
	if v := target.vessel; v != nil {
		resp.Vessel = v.Name
		resp.OwnerEmail = v.Spec.OwnerEmail
		resp.Phase = string(v.Status.Phase)
		resp.FailureReason = v.Status.FailureReason
		chat := v.Spec.Chat
		if target.hasChat {
			chat = target.chat.ID
		}
		c, _ := v.Chat(chat)
		resp.Activity = string(c.Activity)
		resp.LastTurnReason = string(c.LastTurnReason)
		resp.LastTurnDetail = c.LastTurnDetail
		if t := c.LastTurnEndedAt; t != nil {
			ended := t.Time
			resp.LastTurnEndedAt = &ended
		}
	}

	slog.InfoContext(r.Context(), "transcript: served", "caller", caller.Name, "target", id, "via", target.via,
		"returned", len(msgs), "total", total)
	w.Header().Set("Content-Type", "application/json")
	if err := json.NewEncoder(w).Encode(resp); err != nil {
		slog.WarnContext(r.Context(), "transcript: encode failed", "target", id, "error", err)
	}
}

// transcriptTarget extracts {id} from /agent/session/{id}/transcript.
func transcriptTarget(path string) (string, bool) {
	rest := strings.TrimPrefix(path, "/agent/session/")
	if rest == path {
		return "", false
	}
	id, suffix, found := strings.Cut(rest, "/")
	if !found || suffix != "transcript" || id == "" {
		return "", false
	}
	return id, true
}

// readTarget is what one transcript read resolved to. vessel is nil once the chat's vessel is gone;
// hasChat is false for a vessel that never recorded one.
type readTarget struct {
	vessel  *poseidonv1alpha1.Vessel
	chat    chatstore.ChatRecord
	hasChat bool
	via     string
}

// resolve finds the chat id names and returns it only when the caller's owner may read it; nil, nil
// is a 404. An unowned caller reads nothing, so a gap in ownership attribution fails closed.
func (h *TranscriptHandler) resolve(ctx context.Context, caller *poseidonv1alpha1.Vessel, id, sessionKey string) (*readTarget, error) {
	ownerID := caller.Spec.OwnerID
	if ownerID == "" {
		slog.InfoContext(ctx, "transcript: refused, caller has no owner", "caller", caller.Name, "target", id)
		return nil, nil
	}
	chatsOn := h.Chats != nil

	t := &readTarget{}
	var v poseidonv1alpha1.Vessel
	err := h.K8s.Get(ctx, client.ObjectKey{Namespace: h.Namespace, Name: id}, &v)
	switch {
	case err == nil:
		t.vessel = &v
		if source, key, ok := chatSourceKey(&v, sessionKey); ok && chatsOn {
			if t.chat, t.hasChat, err = h.Chats.ChatBySourceKey(ctx, source, key); err != nil {
				return nil, err
			}
		}
	case !kerrors.IsNotFound(err):
		return nil, err
	case !chatsOn:
		return nil, nil
	default:
		if t.chat, t.hasChat, err = h.Chats.ChatByRouteID(ctx, id); err != nil || !t.hasChat {
			return nil, err
		}
		if host := t.chat.Vessel; host != "" {
			var hv poseidonv1alpha1.Vessel
			switch err := h.K8s.Get(ctx, client.ObjectKey{Namespace: h.Namespace, Name: host}, &hv); {
			case err == nil:
				t.vessel = &hv
			case !kerrors.IsNotFound(err):
				return nil, err
			}
		}
	}

	targetVessel := t.chat.Vessel
	if t.vessel != nil {
		targetVessel = t.vessel.Name
	}
	if targetVessel != caller.Name && !SharedPolicyFromContext(ctx).Allowed(sharedpolicy.CapOtherSessions) {
		slog.InfoContext(ctx, "transcript: refused by shared policy", "caller", caller.Name, "target", id)
		return nil, nil
	}

	if t.vessel != nil && t.vessel.Spec.OwnerID == ownerID {
		t.via = "owner"
		return t, nil
	}
	if !t.hasChat || h.Grant == nil {
		slog.InfoContext(ctx, "transcript: refused, not the owner", "caller", caller.Name, "target", id)
		return nil, nil
	}
	ok, err := h.Grant(ctx, ownerID, t.chat)
	if err != nil {
		return nil, err
	}
	if !ok {
		slog.InfoContext(ctx, "transcript: refused, no grant on the chat", "caller", caller.Name, "target", id, "chat", t.chat.ID)
		return nil, nil
	}
	t.via = "grant"
	return t, nil
}

// messages returns the target chat's newest limit messages in order, and how many it holds.
func (h *TranscriptHandler) messages(ctx context.Context, t *readTarget, limit int) ([]TranscriptMessage, int, error) {
	if !t.hasChat {
		return []TranscriptMessage{}, 0, nil
	}
	rows, err := h.Chats.Messages(ctx, t.chat.ID)
	if err != nil {
		return nil, 0, err
	}

	total := len(rows)
	if len(rows) > limit {
		rows = rows[len(rows)-limit:]
	}
	out := make([]TranscriptMessage, len(rows))
	for i, m := range rows {
		text, truncated := clampText(m.Text, maxTranscriptMessageText)
		out[i] = TranscriptMessage{
			Role:        m.Role,
			Text:        text,
			Seq:         m.Seq,
			CreatedAt:   m.CreatedAt,
			AuthorEmail: m.AuthorEmail,
			AuthorName:  m.AuthorName,
			Origin:      m.Origin,
			Truncated:   truncated,
		}
	}
	return out, total, nil
}

// clampText trims s to max runes, reporting whether it cut anything. Runes, not
// bytes, so a cut never lands mid-character and produces invalid UTF-8.
func clampText(s string, max int) (string, bool) {
	runes := []rune(s)
	if len(runes) <= max {
		return s, false
	}
	return string(runes[:max]), true
}

package agentapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"regexp"
	"strings"
	"sync"
	"time"

	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"
	"github.com/RapidataAI/poseidon-core/gateway/internal/chathub"
	"github.com/RapidataAI/poseidon-core/gateway/internal/chatstore"
	"github.com/RapidataAI/poseidon-core/gateway/internal/extpoints"
	"github.com/RapidataAI/poseidon-core/gateway/internal/vessel"
	"github.com/RapidataAI/poseidon-core/pkg/chatsession"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
)

const (
	maxStreamText     = 32 * 1024
	heartbeatThrottle = 60 * time.Second
	maxTouchEntries   = 10_000
	// maxAnchor bounds a transcript anchor: it is copied into the Vessel CR by every fork from it.
	maxAnchor = 256
)

type chatRecorder interface {
	EnsureChatBySourceKey(ctx context.Context, authorID, source, externalKey, title string) (string, error)
	ChatIDBySourceKey(ctx context.Context, source, externalKey string) (string, error)
	Append(ctx context.Context, chatID string, in chatstore.AppendInput) (int64, error)
	RecentMessages(ctx context.Context, chatID string, limit int32) ([]chatstore.Msg, error)
	SetMessageTranscriptUUID(ctx context.Context, chatID string, seq int64, transcriptUUID string) error
}

// ChatStreamHandler relays transcript turns from agent pods into dashboard SSE/DB and external channels.
type ChatStreamHandler struct {
	Channels  *extpoints.Channels
	ChatStore chatRecorder
	Hub       *chathub.Hub
	Router    *vessel.Router
	Relays    interface{ IsRelayEcho(text string) bool }

	touchMu   sync.Mutex
	lastTouch map[string]time.Time
}

// StreamRequest is the JSON body the pod tailer POSTs per turn; Role "user" is a turn typed into the pane.
type StreamRequest struct {
	Text       string              `json:"text"`
	Role       string              `json:"role,omitempty"`
	SessionKey string              `json:"sessionKey,omitempty"`
	UUID       string              `json:"uuid,omitempty"`
	Usage      *chatstore.MsgUsage `json:"usage,omitempty"`
	Compaction *Compaction         `json:"compaction,omitempty"`
}

// Compaction describes a relayed compact_boundary event.
type Compaction struct {
	Trigger   string `json:"trigger"`
	PreTokens int    `json:"preTokens"`
}

func compactionNotice(c Compaction, turnInFlight bool) string {
	size := ""
	if c.PreTokens > 0 {
		size = fmt.Sprintf(" (%dk tokens summarized)", (c.PreTokens+500)/1000)
	}
	switch {
	case c.Trigger == "manual":
		return chatstore.CompactionNotePrefix + " on request" + size + "."
	case !turnInFlight:
		return chatstore.CompactionNotePrefix + " while idle" + size + ", before the prompt cache expired. The context limit was not reached."
	default:
		return chatstore.CompactionNotePrefix + ": the conversation reached its context limit" + size + "."
	}
}

func decodeStreamRequest(w http.ResponseWriter, r *http.Request) (*poseidonv1alpha1.Vessel, StreamRequest, bool) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return nil, StreamRequest{}, false
	}
	v := VesselFromContext(r.Context())
	if v == nil {
		http.Error(w, "unauthenticated", http.StatusUnauthorized)
		return nil, StreamRequest{}, false
	}
	var req StreamRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "bad json body: "+err.Error(), http.StatusBadRequest)
		return nil, StreamRequest{}, false
	}
	if req.Text == "" {
		http.Error(w, "text is required", http.StatusBadRequest)
		return nil, StreamRequest{}, false
	}
	if len(req.UUID) > maxAnchor {
		req.UUID = ""
	}
	if len(req.Text) > maxStreamText {
		req.Text = req.Text[:maxStreamText]
	}
	return v, req, true
}

func (h *ChatStreamHandler) ensureDashboardChat(ctx context.Context, ownerID, sessionKey, op string) (string, bool) {
	if h.ChatStore == nil {
		return "", false
	}
	if sessionKey == "" || ownerID == "" {
		slog.WarnContext(ctx, "chat stream: cannot "+op, "owner", ownerID, "sessionKey", sessionKey)
		return "", false
	}
	chatID, err := h.ChatStore.EnsureChatBySourceKey(ctx, ownerID, chatstore.SourceDashboard, sessionKey, "")
	if err != nil {
		slog.WarnContext(ctx, "chat stream: "+op+" — ensure chat failed", "error", err)
		return "", false
	}
	return chatID, true
}

// dashboardSessionKey returns the dashboard chat key v may write under; unregistered keys
// other than v.Name are rejected so a vessel cannot inject into another chat.
func dashboardSessionKey(ctx context.Context, v *poseidonv1alpha1.Vessel, sessionKey string) (string, bool) {
	src, key, ok := chatSourceKey(v, sessionKey)
	if ok && src == chatstore.SourceDashboard {
		return key, true
	}
	if space, _, tagged := sessionChatPair(v, sessionKey); space == chatsession.DashboardChatSpace && !tagged {
		slog.WarnContext(ctx, "agentapi: ignoring unregistered dashboard session key", "vessel", v.Name, "sessionKey", sessionKey)
	}
	return "", false
}

func (h *ChatStreamHandler) shouldTouch(v *poseidonv1alpha1.Vessel) bool {
	if v.Status.LastActivityTime != nil && time.Since(v.Status.LastActivityTime.Time) <= heartbeatThrottle {
		return false
	}
	now := time.Now()
	h.touchMu.Lock()
	defer h.touchMu.Unlock()
	if prev, ok := h.lastTouch[v.Name]; ok && now.Sub(prev) <= heartbeatThrottle {
		return false
	}
	if h.lastTouch == nil || len(h.lastTouch) >= maxTouchEntries {
		h.lastTouch = map[string]time.Time{}
	}
	h.lastTouch[v.Name] = now
	return true
}

// HandleStream implements POST /agent/chat/stream.
func (h *ChatStreamHandler) HandleStream(w http.ResponseWriter, r *http.Request) {
	v, req, ok := decodeStreamRequest(w, r)
	if !ok {
		return
	}
	req.SessionKey = strings.TrimSpace(req.SessionKey)
	// Resolve unregistered sessionKey live before routing or touching so informer lag never drops or misroutes replies.
	v, err := resolveVesselForSession(r.Context(), v, req.SessionKey)
	if err != nil {
		writeSessionResolveError(w, err)
		return
	}
	if req.Role == "user" {
		h.recordUserTurn(r.Context(), v, req.SessionKey, req.Text, req.UUID)
	} else if err := h.relayReply(r.Context(), v, req); err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// recordUserTurn records a turn typed into the pane of a dashboard chat, dropping the echo of one the gateway queued.
func (h *ChatStreamHandler) recordUserTurn(ctx context.Context, v *poseidonv1alpha1.Vessel, sessionKey, text, uuid string) {
	if key, ok := dashboardSessionKey(ctx, v, sessionKey); ok {
		h.recordDashboardUserMessage(ctx, v.Name, v.Spec.OwnerID, key, text, uuid)
	}
}

// relayReply posts the agent's reply to the chat in pane req.SessionKey: the dashboard's, or the channel that
// launched the vessel; v is already resolved for that pane.
func (h *ChatStreamHandler) relayReply(ctx context.Context, v *poseidonv1alpha1.Vessel, req StreamRequest) error {
	if h.Router != nil && h.shouldTouch(v) {
		h.Router.TouchActivity(ctx, v.Name)
	}
	space, _, _ := sessionChatPair(v, req.SessionKey)
	if space == "" {
		return nil
	}
	if space == chatsession.DashboardChatSpace {
		if key, ok := dashboardSessionKey(ctx, v, req.SessionKey); ok {
			h.Hub.Publish(key, chathub.Event{Text: req.Text})
			h.recordDashboardReply(ctx, v.Spec.OwnerID, key, req.Text, req.Usage, req.UUID)
		}
		return nil
	}
	chat, ok := sessionChannelChat(ctx, h.chatIDs(), v, req.SessionKey)
	if !ok {
		return nil
	}
	if h.Channels.Detached(ctx, chat) {
		h.Hub.Publish(v.Name, chathub.Event{Text: req.Text})
		h.recordChannelReply(ctx, v.Spec.OwnerID, chat, req.Text, req.Usage, req.UUID)
		return nil
	}
	if err := h.Channels.Reply(ctx, chat, req.Text); err != nil {
		if !errors.Is(err, moduleapi.ErrNoChannel) {
			slog.ErrorContext(ctx, "chat stream post failed", "vessel", v.Name, "source", chat.Source, "key", chat.ExternalKey, "error", err)
			return fmt.Errorf("post failed: %w", err)
		}
		slog.WarnContext(ctx, "chat stream: no channel active; recording reply to transcript only",
			"vessel", v.Name, "source", chat.Source, "key", chat.ExternalKey)
	}
	// Recorded only after the channel took it, so a retry does not double-record.
	h.recordChannelReply(ctx, v.Spec.OwnerID, chat, req.Text, req.Usage, req.UUID)
	return nil
}

func (h *ChatStreamHandler) chatIDs() ChatIDs {
	if h.ChatStore == nil {
		return nil
	}
	return h.ChatStore
}

// chatSourceKey resolves the (source, external_key) a vessel's session writes into;
// unregistered session keys other than v.Name are rejected so a vessel cannot target another chat.
func chatSourceKey(v *poseidonv1alpha1.Vessel, sessionKey string) (source, externalKey string, ok bool) {
	space, thread, tagged := sessionChatPair(v, sessionKey)
	if sessionKey != "" && sessionKey != v.Name && !tagged {
		return "", "", false
	}
	if space != chatsession.DashboardChatSpace {
		origin, ok := chatsession.ExternalOrigin(v.Annotations, space, thread)
		return origin.Source, origin.Key, ok
	}
	if sessionKey == "" || sessionKey == v.Name {
		return chatstore.SourceDashboard, v.Name, true
	}
	return chatstore.SourceDashboard, sessionKey, true
}

func chatHostSession(rec chatstore.ChatRecord) (name, sessionKey string) {
	if rec.Source != chatstore.SourceDashboard {
		return rec.Vessel, ""
	}
	return chatstore.ResolveTarget(rec.Source, rec.ExternalKey, rec.Vessel)
}

func (h *ChatStreamHandler) recordChannelReply(ctx context.Context, ownerID string, chat moduleapi.ChannelChat, text string, usage *chatstore.MsgUsage, transcriptUUID string) {
	if h.ChatStore == nil {
		return
	}
	chatID := chat.ID
	if chatID == "" {
		if ownerID == "" {
			slog.WarnContext(ctx, "chat stream: cannot record channel reply", "source", chat.Source, "key", chat.ExternalKey)
			return
		}
		var err error
		if chatID, err = h.ChatStore.EnsureChatBySourceKey(ctx, ownerID, chat.Source, chat.ExternalKey, ""); err != nil {
			slog.WarnContext(ctx, "chat stream: record channel reply — ensure chat failed", "error", err)
			return
		}
	}
	if _, err := h.ChatStore.Append(ctx, chatID, chatstore.AppendInput{
		Role: chatstore.RoleAssistant, Text: text, Usage: usage, TranscriptUUID: transcriptUUID,
	}); err != nil {
		slog.WarnContext(ctx, "chat stream: record channel reply — append failed", "error", err)
	}
}

func (h *ChatStreamHandler) recordDashboardReply(ctx context.Context, ownerID, sessionKey, text string, usage *chatstore.MsgUsage, transcriptUUID string) {
	chatID, ok := h.ensureDashboardChat(ctx, ownerID, sessionKey, "record dashboard reply")
	if !ok {
		return
	}
	if _, err := h.ChatStore.Append(ctx, chatID, chatstore.AppendInput{
		Role: chatstore.RoleAssistant, Text: text, Usage: usage, TranscriptUUID: transcriptUUID,
	}); err != nil {
		slog.WarnContext(ctx, "chat stream: record dashboard reply — append failed", "error", err)
	}
}

const (
	userEchoWindow = 10 * time.Minute
	userDedupScan  = 12
)

const autoFixPromptOpening = "Automated PR health check ("

type recordedRelayEcho interface {
	IsRecordedRelayEcho(vesselName, sessionKey, text string) bool
}

func (h *ChatStreamHandler) isRelayPromptEcho(vesselName, sessionKey, text string) bool {
	if isCoreRelayEcho(text) {
		return true
	}
	if h.Relays != nil {
		if vesselName != "" {
			if rec, ok := h.Relays.(recordedRelayEcho); ok && rec.IsRecordedRelayEcho(vesselName, sessionKey, text) {
				return true
			}
		}
		if h.Relays.IsRelayEcho(text) {
			return true
		}
	}
	return false
}

func isCoreRelayEcho(text string) bool {
	t := strings.TrimSpace(text)
	return strings.HasPrefix(t, reviewPostedOpening) ||
		strings.HasPrefix(t, readyForReviewOpening) ||
		strings.HasPrefix(t, commentPostedOpening) ||
		strings.HasPrefix(t, prMergedOpening) ||
		strings.HasPrefix(t, watchedReviewPostedOpening) ||
		strings.HasPrefix(t, watchedCommentPostedOpening) ||
		strings.HasPrefix(t, watchedPRMergedOpening) ||
		strings.HasPrefix(t, watchedPRClosedOpening) ||
		strings.HasPrefix(t, autoFixPromptOpening) ||
		strings.HasPrefix(t, watchedAlertPromptOpening) ||
		strings.HasPrefix(t, chatsession.ResumePromptOpening) ||
		strings.HasPrefix(t, vessel.LimitResumePromptOpening)
}

const resumeMemoryNote = "The session was stopped for memory before the agent's turn finished: it reached its own limit, or its node was full. Poseidon restarted it and asked the agent to carry on."

const resumeNodeMemoryNote = "The session's node was low on memory and stopped it before the agent's turn finished. Poseidon restarted it and asked the agent to carry on."

const resumeNote = "The session's pod stopped before the agent's turn finished. Poseidon restarted it and asked the agent to carry on."

const limitResumeNote = "The usage limit reset. Poseidon asked the agent to carry on."

var pastedContentBlock = regexp.MustCompile(
	`(?s)<pasted_content id="[^"]*">\n?(.*?)\n?</pasted_content(?: id="[^"]*")?>`,
)

func unwrapPastedContent(text string) string {
	return pastedContentBlock.ReplaceAllString(text, "${1}")
}

// HandleCommandOutput implements POST /agent/chat/command, recording slash command output as a system note.
func (h *ChatStreamHandler) HandleCommandOutput(w http.ResponseWriter, r *http.Request) {
	v, req, ok := decodeStreamRequest(w, r)
	if !ok {
		return
	}

	sessionKey := strings.TrimSpace(req.SessionKey)
	key, ok := dashboardSessionKey(r.Context(), v, sessionKey)
	if !ok {
		w.WriteHeader(http.StatusNoContent)
		return
	}

	if req.Compaction != nil {
		chat, _ := v.ChatOfSession(sessionKey)
		req.Text = compactionNotice(*req.Compaction, v.ChatTurnInFlight(chat))
	}
	h.recordCommandOutput(r.Context(), v.Spec.OwnerID, key, req.Text)
	w.WriteHeader(http.StatusNoContent)
}

func (h *ChatStreamHandler) recordCommandOutput(ctx context.Context, ownerID, sessionKey, text string) {
	chatID, ok := h.ensureDashboardChat(ctx, ownerID, sessionKey, "record command output")
	if !ok {
		return
	}
	if _, err := h.ChatStore.Append(ctx, chatID, chatstore.AppendInput{Role: chatstore.RoleSystem, Text: text}); err != nil {
		slog.WarnContext(ctx, "chat stream: record command output — append failed", "error", err)
	}
}

// recordDashboardUserMessage stores tmux-typed prompts (unattributed; composer prompts are recorded by web).
func (h *ChatStreamHandler) recordDashboardUserMessage(ctx context.Context, vesselName, ownerID, sessionKey, text, transcriptUUID string) {
	chatID, ok := h.ensureDashboardChat(ctx, ownerID, sessionKey, "record dashboard user message")
	if !ok {
		return
	}

	text = unwrapPastedContent(text)

	var note string
	switch strings.TrimSpace(text) {
	case chatsession.ResumePrompt:
		note = resumeNote
	case chatsession.ResumePromptMemory:
		note = resumeMemoryNote
	case chatsession.ResumePromptNodeMemory:
		note = resumeNodeMemoryNote
	case vessel.LimitResumePrompt:
		note = limitResumeNote
	}
	if note != "" {
		if _, err := h.ChatStore.Append(ctx, chatID, chatstore.AppendInput{Role: chatstore.RoleSystem, Text: note}); err != nil {
			slog.WarnContext(ctx, "chat stream: record resume note — append failed", "error", err)
		}
		return
	}
	if h.isRelayPromptEcho(vesselName, sessionKey, text) {
		return
	}

	recent, err := h.ChatStore.RecentMessages(ctx, chatID, userDedupScan)
	if err != nil {
		slog.WarnContext(ctx, "chat stream: record dashboard user message — recent lookup failed", "error", err)
	}
	trimmed := strings.TrimSpace(text)
	cutoff := time.Now().Add(-userEchoWindow)
	anchor := func(seq int64) {
		if err := h.ChatStore.SetMessageTranscriptUUID(ctx, chatID, seq, transcriptUUID); err != nil {
			slog.WarnContext(ctx, "chat stream: backfill transcript anchor failed", "chat", chatID, "seq", seq, "error", err)
		}
	}
	for _, m := range recent {
		if m.Role != chatstore.RoleUser || !m.CreatedAt.After(cutoff) {
			continue
		}
		stored := strings.TrimSpace(m.Text)
		switch {
		case stored == "" && len(m.Images) > 0:
			anchor(m.Seq)
			return
		case stored == "":
			continue
		case trimmed == stored:
			anchor(m.Seq)
			return
		case strings.HasPrefix(trimmed, stored+"\n\n["):
			anchor(m.Seq)
			return
		}
	}

	if _, err := h.ChatStore.Append(ctx, chatID, chatstore.AppendInput{
		Role: chatstore.RoleUser, Text: text, Origin: chatstore.OriginTerminal, TranscriptUUID: transcriptUUID,
	}); err != nil {
		slog.WarnContext(ctx, "chat stream: record dashboard user message — append failed", "error", err)
	}
}

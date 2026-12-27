package web

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"

	kerrors "k8s.io/apimachinery/pkg/api/errors"
	"sigs.k8s.io/controller-runtime/pkg/client"

	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"
	"github.com/RapidataAI/poseidon-core/gateway/internal/auth"
	"github.com/RapidataAI/poseidon-core/gateway/internal/chatstore"
	"github.com/RapidataAI/poseidon-core/gateway/internal/packs"
	"github.com/RapidataAI/poseidon-core/gateway/internal/vessel"
	"github.com/RapidataAI/poseidon-core/pkg/chatsession"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
)

// chatPromptRequest is the body for POST /api/sessions/{id}/prompt.
type chatPromptRequest struct {
	Prompt string `json:"prompt"`
	turnTarget
	// Model optionally pins the model for a chat at creation. Read by
	// POST /api/sessions/{name}/chats (opening an extra chat on a vessel);
	// the follow-up /prompt path ignores it (the model is changed via /model).
	Model string `json:"model,omitempty"`
	// Images are references to images the user attached (uploaded up front via
	// POST /api/chats/images). The operator fetches their bytes into the pod and
	// the delivered prompt names the in-pod paths; an image-only message (no
	// text) is allowed when this is non-empty.
	Images []promptImage `json:"images,omitempty"`
}

// loadChatVessel fetches the vessel. On any failure it writes the response and returns ok=false.
func (h *sessionsHandler) loadChatVessel(ctx context.Context, w http.ResponseWriter, name string) (*poseidonv1alpha1.Vessel, bool) {
	var v poseidonv1alpha1.Vessel
	if err := h.k8s.Get(ctx, client.ObjectKey{Namespace: h.namespace, Name: name}, &v); err != nil {
		if kerrors.IsNotFound(err) {
			// The vessel CR is gone — most often reaped by the operator's idle
			// retention (its pod + PVC are cleaned up), so the session can't take
			// new turns. Say so rather than a bare "not found".
			writeJSONError(w, http.StatusNotFound, "session_expired",
				"This session is no longer available — it may have expired after a period of inactivity. Start a new chat to continue.")
			return nil, false
		}
		slog.ErrorContext(ctx, "chat: failed to get session", "name", name, "error", err)
		http.Error(w, "failed to get session", http.StatusInternalServerError)
		return nil, false
	}
	return &v, true
}

// handlePrompt appends a follow-up prompt to a running (or sleeping) cli
// vessel's delivery queue. EnqueuePrompt also stamps LastActivityTime, so a
// sleeping pod wakes and the operator drains the prompt into its tmux session
// once it's up — the same path chat channels and VCS reviews use, tagged
// "web" for the operator's delivery logs.
func (h *sessionsHandler) handlePrompt(w http.ResponseWriter, r *http.Request, name string) {
	ctx := r.Context()
	if h.router == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "chat_unavailable", "chat is not available in this deployment")
		return
	}

	var req chatPromptRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "bad_request", "invalid JSON body")
		return
	}
	prompt := strings.TrimSpace(req.Prompt)
	// An image-only message (no text) is valid: the delivered prompt is then the
	// read-these-files note buildImageDelivery generates.
	if prompt == "" && len(req.Images) == 0 {
		writeJSONError(w, http.StatusBadRequest, "empty_prompt", "a non-empty prompt is required")
		return
	}

	v, ok := h.loadChatVessel(ctx, w, name)
	if !ok {
		return
	}
	v, ok = h.ensureOwnerCredentials(ctx, w, r, v, false)
	if !ok {
		return
	}
	target, pane, ok := req.chatOn(v)
	if !ok {
		writeNoChat(w)
		return
	}
	err := h.promptChat(ctx, v, target, pane, prompt, req.Images, chatTurnBy{user: auth.UserFromContext(ctx), source: "web"})
	var refused *channelRefusal
	switch {
	case err == nil:
	case errors.Is(err, vessel.ErrNoChat):
		writeNoChat(w)
		return
	case errors.Is(err, vessel.ErrCredentialsRequired):
		writeJSONError(w, http.StatusConflict, "owner_credentials_required", err.Error())
		return
	case errors.As(err, &refused):
		writeJSONError(w, http.StatusConflict, refused.code, refused.message)
		return
	default:
		slog.ErrorContext(ctx, "chat: send prompt failed", "name", name, "chat", target, "error", err)
		http.Error(w, "failed to send prompt", http.StatusInternalServerError)
		return
	}
	slog.InfoContext(ctx, "chat: enqueued prompt", "name", name)
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusAccepted)
	json.NewEncoder(w).Encode(map[string]bool{"queued": true})
}

// chatTurnBy is who sends a turn into a chat: the person it is recorded for, the origin and
// client they sent it through (both "" for the dashboard), and the delivery source the operator logs.
type chatTurnBy struct {
	user           *auth.User
	origin, sender string
	source         string
}

// channelRefusal is a channel chat that takes no dashboard turns yet.
type channelRefusal struct{ code, message string }

func (e *channelRefusal) Error() string { return e.message }

// acceptsDashboardTurn is the source and key a turn into the chat in pane records under; it refuses
// a chat whose channel takes no dashboard turns yet, so a reply never lands in a thread that never saw the question.
func (h *sessionsHandler) acceptsDashboardTurn(ctx context.Context, v *poseidonv1alpha1.Vessel, pane string) (source, key string, err error) {
	source, key, chatID, external, err := h.resolveTurnChat(ctx, v, pane)
	if err != nil {
		return "", "", fmt.Errorf("channel chat lookup: %w", err)
	}
	if !external {
		return source, key, nil
	}
	accepts, err := h.channels.AcceptsDashboard(ctx, []moduleapi.ChannelChat{channelChat(chatID, source, key, v.Name)})
	if err != nil {
		return "", "", fmt.Errorf("channel accepts-dashboard: %w", err)
	}
	if !accepts[0] {
		code, message := h.channels.DashboardConflict(source)
		return "", "", &channelRefusal{code: code, message: message}
	}
	return source, key, nil
}

// promptChat queues prompt for chat target (running in pane) on v and records it as by's turn.
func (h *sessionsHandler) promptChat(ctx context.Context, v *poseidonv1alpha1.Vessel, target, pane, prompt string,
	images []promptImage, by chatTurnBy) error {
	chatSource, chatKey, err := h.acceptsDashboardTurn(ctx, v, pane)
	if err != nil {
		return err
	}
	// Fold any attached images into the delivered prompt (text + a note naming their in-pod
	// paths), the QueuedImage refs the operator fetches bytes for, and the MsgImage refs persisted
	// on the transcript message.
	delivered, queuedImages, storedImages := buildImageDelivery(prompt, images)
	if err := h.router.EnqueueChatPrompt(ctx, v.Name, target, delivered, by.source, queuedImages); err != nil {
		return err
	}
	// The chat's key is the per-chat session key for an extra session sharing a vessel, else the
	// vessel name; the transcript stores the person's own text, not the path-laden delivered prompt.
	h.recordChatPromptAs(ctx, by, chatSource, chatKey, v.Name, prompt, storedImages)
	// A pre-agent "booting" status keeps a slept pod's wake window from looking blank.
	h.publishBooting(chatKey)
	return nil
}

// newChatOnVesselResponse is returned by POST /api/sessions/{name}/chats: the host vessel and
// the new chat's id, which also names its pane (sessionKey).
type newChatOnVesselResponse struct {
	Name       string `json:"name"`
	Chat       string `json:"chat"`
	SessionKey string `json:"sessionKey"`
	Phase      string `json:"phase,omitempty"`
	Mode       string `json:"mode"`
}

// handleNewChatOnVessel opens a new chat as its own session on an existing
// vessel (POST /api/sessions/{name}/chats), so several related chats can share
// one warm pod without cold-starting a vessel each. It mints a per-chat session
// key, registers its reply-routing on the vessel, records the chat row (bound to
// the host vessel), and — when an opening prompt is supplied — delivers it into
// that session. An empty prompt is allowed: it opens a blank chat the user then
// types into, whose first prompt travels the normal /prompt path keyed by the
// returned session key.
func (h *sessionsHandler) handleNewChatOnVessel(w http.ResponseWriter, r *http.Request, name string) {
	ctx := r.Context()
	if h.router == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "chat_unavailable", "chat is not available in this deployment")
		return
	}
	if !h.rbacAllowed(ctx, moduleapi.CapSpawnVessel) {
		writeJSONError(w, http.StatusForbidden, "forbidden", "your account is not permitted to start a chat")
		return
	}

	var req chatPromptRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil && !errors.Is(err, io.EOF) {
		writeJSONError(w, http.StatusBadRequest, "bad_request", "invalid JSON body")
		return
	}

	// Enforce the chat scope (cli session, exists) before mutating anything.
	v, ok := h.loadChatVessel(ctx, w, name)
	if !ok {
		return
	}
	if se := h.agents.Check(vesselSelection(v, strings.TrimSpace(req.Model))); se != nil {
		writeJSONError(w, se.Status, se.Code, se.Message)
		return
	}
	v, ok = h.ensureOwnerCredentials(ctx, w, r, v, false)
	if !ok {
		return
	}

	chatID, err := h.router.NewChat(ctx, name)
	if err != nil {
		slog.ErrorContext(ctx, "chat: new chat on vessel — allocate session failed", "vessel", name, "error", err)
		http.Error(w, "failed to open chat", http.StatusInternalServerError)
		return
	}

	if model := strings.TrimSpace(req.Model); model != "" {
		if err := h.router.SetChatModel(ctx, name, chatID, model); err != nil {
			slog.ErrorContext(ctx, "chat: new chat on vessel — set model failed", "vessel", name, "session", chatID, "model", model, "error", err)
		}
	}

	prompt := strings.TrimSpace(req.Prompt)
	if prompt != "" || len(req.Images) > 0 {
		delivered, queuedImages, storedImages := buildImageDelivery(prompt, req.Images)
		if err := h.router.EnqueueChatPrompt(ctx, name, chatID, delivered, "web", queuedImages); err != nil {
			if errors.Is(err, vessel.ErrCredentialsRequired) {
				writeJSONError(w, http.StatusConflict, "owner_credentials_required", err.Error())
				return
			}
			slog.ErrorContext(ctx, "chat: new chat on vessel — enqueue prompt failed", "vessel", name, "session", chatID, "error", err)
			http.Error(w, "failed to send first message", http.StatusInternalServerError)
			return
		}
		h.recordDashboardPrompt(ctx, r, chatID, name, prompt, storedImages)
		h.publishBooting(chatID)
	} else {
		// Blank chat: still record the row (bound to the host) so it lists.
		h.recordDashboardPrompt(ctx, r, chatID, name, "", nil)
	}

	slog.InfoContext(ctx, "chat: opened chat on vessel", "vessel", name, "session", chatID)
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusCreated)
	json.NewEncoder(w).Encode(newChatOnVesselResponse{
		Name:       name,
		Chat:       chatID,
		SessionKey: chatID,
		Phase:      string(v.Status.Phase),
		Mode:       sessionModeCli,
	})
}

// resolveTurnChat names the chat row a dashboard turn into pane records into: the stored chat
// outside the dashboard the base pane runs, else the dashboard chat keyed by pane or vessel.
func (h *sessionsHandler) resolveTurnChat(ctx context.Context, v *poseidonv1alpha1.Vessel, pane string) (source, key, chatID string, external bool, err error) {
	if pane == "" {
		origin, ok := chatsession.ExternalOrigin(v.Annotations, v.Annotations[chatsession.ChatSpaceAnnotation],
			v.Annotations[chatsession.ChatThreadAnnotation])
		if ok {
			if chatID, err = h.chatStore.ChatIDBySourceKey(ctx, origin.Source, origin.Key); err != nil || chatID != "" {
				return origin.Source, origin.Key, chatID, chatID != "", err
			}
		}
		return chatstore.SourceDashboard, v.Name, "", false, nil
	}
	return chatstore.SourceDashboard, pane, "", false, nil
}

// recordDashboardPrompt records a dashboard chat prompt into Postgres, keyed on
// chatKey (the per-chat session key when the chat rides an extra session on a
// vessel, else the vessel name) so a chat's prompts accrue to one row. hostVessel
// is the actual pod the chat runs in: it's persisted on the chat row when the
// chat is a keyed session (so the chat resolves back to its host) and bound onto
// the message's attachments so the in-pod agent image fetch is gated to that
// vessel. images are the transcript-side refs (no bytes). An empty prompt with no
// images still ensures the chat row (so a freshly-opened chat lists) but appends
// nothing. Best-effort — an error is logged.
func (h *sessionsHandler) recordDashboardPrompt(ctx context.Context, r *http.Request, chatKey, hostVessel, prompt string, images []chatstore.MsgImage) {
	h.recordChatPrompt(ctx, r, chatstore.SourceDashboard, chatKey, hostVessel, prompt, images)
}

// recordChatPrompt is recordDashboardPrompt for any source; a detached channel chat records
// under its own source and "<space>|<thread>" key.
func (h *sessionsHandler) recordChatPrompt(ctx context.Context, r *http.Request, source, chatKey, hostVessel, prompt string, images []chatstore.MsgImage) {
	h.recordChatPromptAs(ctx, chatTurnBy{user: auth.UserFromContext(r.Context())}, source, chatKey, hostVessel, prompt, images)
}

// recordChatPromptAs is recordChatPrompt authored by by.user; nil records nothing.
func (h *sessionsHandler) recordChatPromptAs(ctx context.Context, by chatTurnBy, source, chatKey, hostVessel, prompt string, images []chatstore.MsgImage) {
	if by.user == nil {
		return
	}
	authorID := by.user.ID
	vesselName := ""
	if source == chatstore.SourceDashboard {
		vesselName = hostVessel
	}
	chatID, err := h.chatStore.EnsureChatOnVessel(ctx, authorID, source, chatKey, vesselName, "")
	if err != nil {
		slog.WarnContext(ctx, "chat: record dashboard prompt — ensure chat failed", "error", err)
		return
	}
	if strings.TrimSpace(prompt) == "" && len(images) == 0 {
		return // row ensured; nothing to append for an opening-blank chat
	}
	if _, err := h.chatStore.Append(ctx, chatID, chatstore.AppendInput{
		Role: chatstore.RoleUser, AuthorID: authorID, Text: prompt, Images: images, Origin: by.origin, Sender: by.sender,
	}); err != nil {
		slog.WarnContext(ctx, "chat: record dashboard prompt — append failed", "error", err)
	}
	// Claim the uploaded attachments for this chat + host vessel, so the
	// transcript can serve them (owner+chat gate) and the operator can fetch them
	// into the pod (bound-vessel gate). Skipped when there are no images.
	if len(images) > 0 {
		ids := make([]string, 0, len(images))
		for _, img := range images {
			ids = append(ids, img.ID)
		}
		if err := h.chatStore.BindAttachments(ctx, chatID, hostVessel, authorID, ids); err != nil {
			slog.WarnContext(ctx, "chat: record dashboard prompt — bind attachments failed", "error", err)
		}
	}
}

// chatInterruptRequest is the body for POST /api/sessions/{id}/interrupt.
type chatInterruptRequest struct {
	turnTarget
}

// handleInterrupt is the "wrong prompt" stop button: it appends an abort request
// to the vessel's interrupt queue. The operator drains it ahead of prompt
// delivery — discarding a still-queued wrong prompt for that session and sending
// Escape to interrupt a turn already running — the same enqueue-then-drain shape
// as handlePrompt, so it can't be lost to a request-scoped timeout.
func (h *sessionsHandler) handleInterrupt(w http.ResponseWriter, r *http.Request, name string) {
	ctx := r.Context()
	if h.router == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "chat_unavailable", "chat is not available in this deployment")
		return
	}

	// The body is optional: an empty one (dedicated chat) still decodes cleanly.
	var req chatInterruptRequest
	if r.Body != nil {
		_ = json.NewDecoder(r.Body).Decode(&req)
	}

	v, ok := h.loadChatVessel(ctx, w, name)
	if !ok {
		return
	}
	chat, _, ok := req.chatOn(v)
	if !ok {
		writeNoChat(w)
		return
	}
	if err := h.router.InterruptChat(ctx, name, chat); err != nil {
		if errors.Is(err, vessel.ErrNoChat) {
			writeNoChat(w)
			return
		}
		if errors.Is(err, vessel.ErrCredentialsRequired) {
			writeJSONError(w, http.StatusConflict, "owner_credentials_required", err.Error())
			return
		}
		slog.ErrorContext(ctx, "chat: enqueue interrupt failed", "name", name, "chat", chat, "error", err)
		http.Error(w, "failed to interrupt", http.StatusInternalServerError)
		return
	}
	slog.InfoContext(ctx, "chat: enqueued interrupt", "name", name, "chat", chat)
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusAccepted)
	json.NewEncoder(w).Encode(map[string]bool{"interrupted": true})
}

// handleResend is the undelivered card's Resend (POST /api/sessions/{id}/resend): it requeues
// the prompt the operator gave up on, with its source and images, instead of a retyped copy.
func (h *sessionsHandler) handleResend(w http.ResponseWriter, r *http.Request, name string) {
	ctx := r.Context()
	if h.router == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "chat_unavailable", "chat is not available in this deployment")
		return
	}
	var req turnTarget
	if r.Body != nil {
		_ = json.NewDecoder(r.Body).Decode(&req)
	}
	v, ok := h.loadChatVessel(ctx, w, name)
	if !ok {
		return
	}
	v, ok = h.ensureOwnerCredentials(ctx, w, r, v, false)
	if !ok {
		return
	}
	chat, pane, ok := req.chatOn(v)
	if !ok {
		writeNoChat(w)
		return
	}
	if err := h.router.ResendUndelivered(ctx, name, chat); err != nil {
		switch {
		case errors.Is(err, vessel.ErrNoChat):
			writeNoChat(w)
		case errors.Is(err, vessel.ErrNothingUndelivered):
			writeJSONError(w, http.StatusConflict, "nothing_undelivered", "this chat has no undelivered message")
		case errors.Is(err, vessel.ErrCredentialsRequired):
			writeJSONError(w, http.StatusConflict, "owner_credentials_required", err.Error())
		default:
			slog.ErrorContext(ctx, "chat: resend undelivered failed", "name", name, "chat", chat, "error", err)
			http.Error(w, "failed to resend", http.StatusInternalServerError)
		}
		return
	}
	h.publishBooting(streamKeyFor(name, pane))
	slog.InfoContext(ctx, "chat: requeued undelivered prompt", "name", name, "chat", chat)
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusAccepted)
	json.NewEncoder(w).Encode(map[string]bool{"queued": true})
}

// chatApprovePlanRequest is the body for POST /api/sessions/{id}/approve-plan.
type chatApprovePlanRequest struct {
	turnTarget
}

// handleApprovePlan is the "Approve plan" button: it appends a plan-approval
// marker to the vessel's delivery queue. The agent is blocked at the
// ExitPlanMode plan-review dialog (activity waiting, kind "plan"); the operator
// drains the marker by selecting that dialog's proceed option in the target tmux
// session, so the agent leaves plan mode and starts building. Same
// enqueue-then-drain shape as handleInterrupt, so it survives a request-scoped
// timeout. Iterating on the plan instead is still a normal follow-up prompt.
func (h *sessionsHandler) handleApprovePlan(w http.ResponseWriter, r *http.Request, name string) {
	ctx := r.Context()
	if h.router == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "chat_unavailable", "chat is not available in this deployment")
		return
	}

	// The body is optional: an empty one (dedicated chat) still decodes cleanly.
	var req chatApprovePlanRequest
	if r.Body != nil {
		_ = json.NewDecoder(r.Body).Decode(&req)
	}

	v, ok := h.loadChatVessel(ctx, w, name)
	if !ok {
		return
	}
	chat, _, ok := req.chatOn(v)
	if !ok {
		writeNoChat(w)
		return
	}
	if err := h.router.ApproveChatPlan(ctx, name, chat); err != nil {
		if errors.Is(err, vessel.ErrNoChat) {
			writeNoChat(w)
			return
		}
		if errors.Is(err, vessel.ErrCredentialsRequired) {
			writeJSONError(w, http.StatusConflict, "owner_credentials_required", err.Error())
			return
		}
		slog.ErrorContext(ctx, "chat: enqueue approve failed", "name", name, "chat", chat, "error", err)
		http.Error(w, "failed to approve plan", http.StatusInternalServerError)
		return
	}
	slog.InfoContext(ctx, "chat: enqueued plan approval", "name", name, "chat", chat)
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusAccepted)
	json.NewEncoder(w).Encode(map[string]bool{"approved": true})
}

// chatCompactRequest is the body for POST /api/sessions/{id}/compact.
type chatCompactRequest struct {
	turnTarget
}

// handleCompact is the Compact button: it queues a compaction marker the
// operator drains with whichever compaction the vessel's harness has.
func (h *sessionsHandler) handleCompact(w http.ResponseWriter, r *http.Request, name string) {
	ctx := r.Context()
	if h.router == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "chat_unavailable", "chat is not available in this deployment")
		return
	}

	// The body is optional: an empty one (dedicated chat) still decodes cleanly.
	var req chatCompactRequest
	if r.Body != nil {
		_ = json.NewDecoder(r.Body).Decode(&req)
	}

	v, ok := h.loadChatVessel(ctx, w, name)
	if !ok {
		return
	}
	chat, _, ok := req.chatOn(v)
	if !ok {
		writeNoChat(w)
		return
	}
	if err := h.router.CompactChat(ctx, name, chat); err != nil {
		if errors.Is(err, vessel.ErrNoChat) {
			writeNoChat(w)
			return
		}
		if errors.Is(err, vessel.ErrCredentialsRequired) {
			writeJSONError(w, http.StatusConflict, "owner_credentials_required", err.Error())
			return
		}
		slog.ErrorContext(ctx, "chat: enqueue compact failed", "name", name, "chat", chat, "error", err)
		http.Error(w, "failed to compact", http.StatusInternalServerError)
		return
	}
	slog.InfoContext(ctx, "chat: enqueued compaction", "name", name, "chat", chat)
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusAccepted)
	json.NewEncoder(w).Encode(map[string]bool{"compacting": true})
}

// handleWake stamps LastActivityTime so the operator recreates a slept pod
// against the retained PVC. Viewing a chat never wakes a vessel on its own — a
// human clicks "Wake up", which lands here. Returns the refreshed session so
// the frontend can start polling phase toward Running.
func (h *sessionsHandler) handleWake(w http.ResponseWriter, r *http.Request, name string) {
	ctx := r.Context()
	if h.router == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "chat_unavailable", "chat is not available in this deployment")
		return
	}
	v, ok := h.loadChatVessel(ctx, w, name)
	if !ok {
		return
	}
	v, ok = h.ensureOwnerCredentials(ctx, w, r, v, false)
	if !ok {
		return
	}
	h.router.TouchActivity(ctx, name)
	slog.InfoContext(ctx, "chat: woke session", "name", name)

	// Re-read so the response reflects the LastActivityTime bump (and any phase
	// the operator has already moved to).
	if err := h.k8s.Get(ctx, client.ObjectKey{Namespace: h.namespace, Name: name}, v); err != nil {
		w.WriteHeader(http.StatusAccepted)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusAccepted)
	json.NewEncoder(w).Encode(h.crOnlyResponse(ctx, v, h.isPodReady(ctx, v.Status.PodName)))
}

// repin moves v to its owner's newest packs and settings before a restart, keeping its image;
// an unpinned or profiled vessel stays as it is, and a failed patch restarts on the old pins.
func (h *sessionsHandler) repin(ctx context.Context, v *poseidonv1alpha1.Vessel) {
	if v.Spec.Profile != "" {
		return
	}
	fresh := h.packs.ResolveOrUnpinned(ctx, v.Spec.OwnerID)
	if v.Spec.Snapshot == nil || fresh == nil || len(packs.Diff(v.Spec.Snapshot, fresh)) == 0 {
		return
	}
	fresh.Image = v.Spec.Snapshot.Image
	base := v.DeepCopy()
	v.Spec.Snapshot = fresh
	if err := h.k8s.Patch(ctx, v, client.MergeFrom(base)); err != nil {
		slog.ErrorContext(ctx, "packs: re-pin before restart failed", "name", v.Name, "error", err)
		return
	}
	slog.InfoContext(ctx, "packs: re-pinned for a restart", "name", v.Name)
}

// handleRestart is the "restart pod" button: it signals the operator to recreate
// the vessel's pod against its retained PVC, on its owner's newest packs. Unlike wake
// (which only recreates a pod that's already gone), restart also tears down a pod that's
// up but wedged — a stuck sshd/tmux, a hung agent process, an OOM-looping sidecar. The
// workspace and conversation live on the PVC, so the fresh pod --continues the session.
// Returns the refreshed session so the frontend can poll phase back to Running.
func (h *sessionsHandler) handleRestart(w http.ResponseWriter, r *http.Request, name string) {
	ctx := r.Context()
	if h.router == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "chat_unavailable", "chat is not available in this deployment")
		return
	}
	v, ok := h.loadChatVessel(ctx, w, name)
	if !ok {
		return
	}
	v, ok = h.ensureOwnerCredentials(ctx, w, r, v, true)
	if !ok {
		return
	}
	h.repin(ctx, v)
	if err := h.router.RequestRestart(ctx, name); err != nil {
		if errors.Is(err, vessel.ErrCredentialsRequired) {
			writeJSONError(w, http.StatusConflict, "owner_credentials_required", err.Error())
			return
		}
		slog.ErrorContext(ctx, "chat: request restart failed", "name", name, "error", err)
		http.Error(w, "failed to restart", http.StatusInternalServerError)
		return
	}
	slog.InfoContext(ctx, "chat: requested restart", "name", name)

	// Re-read so the response reflects the status bump (and any phase the operator
	// has already moved to).
	if err := h.k8s.Get(ctx, client.ObjectKey{Namespace: h.namespace, Name: name}, v); err != nil {
		w.WriteHeader(http.StatusAccepted)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusAccepted)
	json.NewEncoder(w).Encode(h.crOnlyResponse(ctx, v, h.isPodReady(ctx, v.Status.PodName)))
}

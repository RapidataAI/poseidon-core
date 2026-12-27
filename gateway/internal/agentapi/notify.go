package agentapi

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"

	"k8s.io/client-go/util/retry"
	"sigs.k8s.io/controller-runtime/pkg/client"

	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"
	"github.com/RapidataAI/poseidon-core/gateway/internal/extpoints"
	"github.com/RapidataAI/poseidon-core/gateway/internal/vessel"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
)

// maxNotifyReason bounds the reason a vessel can push into a chat ping. It has to
// fit a full ExitPlanMode plan (which we relay verbatim), not just a one-line
// question, hence the generous ceiling — the Replier still splits anything past
// Chat's own per-message limit, so this only guards against a pathological wall
// of text, it isn't the wrapping limit.
const maxNotifyReason = 16 * 1024

// WaitNotice records what a chat waits on its person for, and pings the channel chat that launched the vessel: the
// question sits in the session, so a requester who started it from a chat thread has no other signal.
type WaitNotice struct {
	// Channels carry the ping to a chat that lives outside the dashboard; nil carries none.
	Channels *extpoints.Channels
	// Router records the question on the chat's status for the dashboard; nil skips it.
	Router *vessel.Router
	// Chats names the chat a ping goes to; nil leaves its id out.
	Chats ChatIDs
}

// NotifyRequest is what a chat waits on: the question or plan, and Kind WaitKindPlan for a plan review.
type NotifyRequest struct {
	Reason     string `json:"reason,omitempty"`
	SessionKey string `json:"sessionKey,omitempty"`
	Kind       string `json:"kind,omitempty"`
}

// record writes what the chat in pane req.SessionKey waits on, for the dashboard, and returns the
// vessel as patched (v when nothing was); false when no chat runs in the pane, which then gets no ping.
func (h *WaitNotice) record(ctx context.Context, v *poseidonv1alpha1.Vessel, req NotifyRequest) (*poseidonv1alpha1.Vessel, bool) {
	key := strings.TrimSpace(req.SessionKey)
	if h.Router == nil {
		return v, true
	}
	reason := clampReason(strings.TrimSpace(req.Reason))
	if reason == "" {
		return v, true
	}
	patched, err := h.recordWaitingReason(ctx, v.Name, key, reason, req.Kind)
	if errors.Is(err, errNoChatInPane) {
		slog.WarnContext(ctx, "notify: no chat runs in this pane", "vessel", v.Name, "pane", req.SessionKey)
		return v, false
	}
	if err != nil {
		slog.WarnContext(ctx, "notify: record waiting reason failed", "vessel", v.Name, "err", err)
		return v, true
	}
	return patched, true
}

// ping tells the channel chat that launched pane req.SessionKey what it waits on; a dashboard or
// detached chat shows the question there, so it gets no ping.
func (h *WaitNotice) ping(ctx context.Context, v *poseidonv1alpha1.Vessel, req NotifyRequest) error {
	key := strings.TrimSpace(req.SessionKey)
	chat, ok := sessionChannelChat(ctx, h.Chats, v, key)
	if !ok || h.Channels.Detached(ctx, chat) {
		return nil
	}
	if err := h.Channels.Notify(ctx, chat, notifyText(req.Reason, req.Kind, v.Status.URL)); err != nil {
		if errors.Is(err, moduleapi.ErrNoChannel) {
			return nil
		}
		slog.ErrorContext(ctx, "notify post failed", "vessel", v.Name, "source", chat.Source, "key", chat.ExternalKey, "error", err)
		return fmt.Errorf("post failed: %w", err)
	}
	return nil
}

// recordWaitingReason patches the question onto the status of the chat in pane sessionKey.
// Conflict-retried because the activity hook patches the same status subresource concurrently.
func (h *WaitNotice) recordWaitingReason(ctx context.Context, vesselName, sessionKey, reason, kind string) (*poseidonv1alpha1.Vessel, error) {
	key := client.ObjectKey{Namespace: h.Router.Namespace, Name: vesselName}
	var out *poseidonv1alpha1.Vessel
	err := retry.RetryOnConflict(retry.DefaultRetry, func() error {
		var cur poseidonv1alpha1.Vessel
		if err := h.Router.K8s.Get(ctx, key, &cur); err != nil {
			return err
		}
		chat, ok := cur.ChatOfSession(sessionKey)
		if !ok {
			return errNoChatInPane
		}
		patched := cur.DeepCopy()
		patched.SetWaitingReason(chat, reason, kind)
		if err := h.Router.K8s.Status().Patch(ctx, patched, client.MergeFromWithOptions(&cur, client.MergeFromWithOptimisticLock{})); err != nil {
			return err
		}
		out = patched
		return nil
	})
	return out, err
}

// clampReason bounds a reason to maxNotifyReason without slicing through a
// multi-byte rune — a relayed plan can contain non-ASCII text, and a raw byte
// slice would leave invalid UTF-8 that chat channels and the status patch reject.
func clampReason(reason string) string {
	if len(reason) <= maxNotifyReason {
		return reason
	}
	return strings.ToValidUTF8(reason[:maxNotifyReason], "")
}

// notifyText renders the chat ping. Reason, kind, and URL are all optional: a
// vessel with no resolved status URL still gets a useful heads-up, and a hook
// that couldn't extract a reason falls back to the generic line. For a plan
// review (kind WaitKindPlan) the reason is the raw plan markdown, so we prepend
// the review header here — the dashboard renders that plan with an Approve
// button instead, but a chat channel has no button, so the ping keeps the
// reply-to-approve wording.
func notifyText(reason, kind, url string) string {
	var b strings.Builder
	b.WriteString("🙋 *Poseidon needs your input to continue.*")
	if kind == poseidonv1alpha1.WaitKindPlan {
		b.WriteString("\n\n📋 *Plan ready for review — reply to approve, or open the session to iterate:*")
	}
	if reason = clampReason(strings.TrimSpace(reason)); reason != "" {
		b.WriteString("\n\n")
		b.WriteString(reason)
	}
	if url = strings.TrimSpace(url); url != "" {
		fmt.Fprintf(&b, "\n\nOpen the session to answer: %s", url)
	}
	return b.String()
}

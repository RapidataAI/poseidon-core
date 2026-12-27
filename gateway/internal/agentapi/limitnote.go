package agentapi

import (
	"context"
	"log/slog"
	"slices"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/util/retry"
	"sigs.k8s.io/controller-runtime/pkg/client"

	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"
	"github.com/RapidataAI/poseidon-core/gateway/internal/chatstore"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
	"github.com/RapidataAI/poseidon-core/pkg/vesselspec"
)

// limitErrorKinds are the StopFailure matcher values that mean the credential itself ran out: a
// plan, spend or billing limit. A transient overload is not one, since another try may succeed.
var limitErrorKinds = map[string]bool{"rate_limit": true, "billing_error": true}

// turnLimit is the usage limit a report says ended the turn: set by an idle report naming one,
// cleared by every other busy or idle report.
func turnLimit(state poseidonv1alpha1.VesselActivity, req ActivityRequest) string {
	if state == poseidonv1alpha1.VesselActivityIdle && req.Reason == string(poseidonv1alpha1.VesselTurnError) &&
		limitErrorKinds[req.ErrorKind] {
		return req.ErrorKind
	}
	return ""
}

const (
	// limitResumeGrace lets the window reset on the provider's side before the chat is sent on.
	limitResumeGrace = 2 * time.Minute
	// maxResumedWindow is the longest window Poseidon continues a chat after: the 5-hour one, never the weekly.
	maxResumedWindow = 24 * time.Hour
)

// limitResumeAt is when a chat that ended its turn on limit should go on, false when it should not: a
// profiled vessel, a window past maxResumedWindow, a reset outside the window, or a second wake within
// half a window of the last, which bounds a vessel that misreports its own limit.
func limitResumeAt(v *poseidonv1alpha1.Vessel, c poseidonv1alpha1.VesselChat, limit moduleapi.UsageLimit,
	now time.Time) (time.Time, bool) {
	if v.Spec.Profile != "" || c.Limit == "" || limit.Window <= 0 || limit.Window > maxResumedWindow ||
		!limit.ResetsAt.After(now) || limit.ResetsAt.After(now.Add(limit.Window+time.Minute)) {
		return time.Time{}, false
	}
	at := limit.ResetsAt.Add(limitResumeGrace)
	if c.LimitResumedAt != nil && at.Before(c.LimitResumedAt.Add(limit.Window/2)) {
		return time.Time{}, false
	}
	return at, true
}

// scheduleLimitResume records when the chat in pane goes on after its usage limit and says so in the chat.
// The write is dropped when, since recorded, the vessel's spec changed (a login switch, a reassign), it lost
// its owner's credentials or its running pod, the chat moved on, or a message was queued for it.
func (h *ActivityStore) scheduleLimitResume(ctx context.Context, recorded *poseidonv1alpha1.Vessel, pane string,
	limit moduleapi.UsageLimit, now time.Time) {
	if recorded == nil {
		return
	}
	chat, ok := recorded.ChatOfSession(pane)
	if !ok {
		return
	}
	c, _ := recorded.Chat(chat)
	at, ok := limitResumeAt(recorded, c, limit, now)
	if !ok || h.workDone(ctx, recorded.Name) {
		return
	}
	stamp := metav1.NewTime(at)
	var scheduled bool
	err := retry.RetryOnConflict(retry.DefaultRetry, func() error {
		scheduled = false
		cur := recorded.DeepCopy()
		if err := h.Router.K8s.Get(ctx, client.ObjectKeyFromObject(recorded), cur); err != nil {
			return err
		}
		live, ok := cur.Chat(chat)
		if !ok || live.Limit == "" || cur.Generation != recorded.Generation || vesselspec.ReassignBlocked(cur) ||
			cur.Status.Phase != poseidonv1alpha1.VesselPhaseRunning || turnQueued(cur, live.Session) {
			return nil
		}
		base := cur.DeepCopy()
		cur.UpdateChat(chat, func(c *poseidonv1alpha1.VesselChat) bool {
			c.LimitResumeAt = &stamp
			return true
		})
		if err := h.Router.K8s.Status().Patch(ctx, cur, client.MergeFromWithOptions(base, client.MergeFromWithOptimisticLock{})); err != nil {
			return err
		}
		got, _ := cur.Chat(chat)
		scheduled = got.LimitResumeAt != nil
		return nil
	})
	if err != nil {
		slog.WarnContext(ctx, "activity: schedule the limit resume failed", "vessel", recorded.Name, "err", err)
		return
	}
	if scheduled && h.Notes != nil {
		h.Notes.Note(ctx, moduleapi.ChatRef{Vessel: recorded.Name, SessionKey: pane},
			"Poseidon continues this chat at "+at.UTC().Format("15:04 UTC")+", when its usage limit resets.",
			moduleapi.ChatAction{Kind: chatstore.ActionPlatformLimitResume})
	}
}

// turnQueued reports whether a queued item would already start a turn in pane.
func turnQueued(v *poseidonv1alpha1.Vessel, pane string) bool {
	return slices.ContainsFunc(v.Status.PendingPrompts, func(p poseidonv1alpha1.QueuedPrompt) bool {
		return p.SessionKey == pane && (p.Prompt != "" || p.Approve || p.SelectOption != nil)
	})
}

// workDone reports whether vessel name's work is finished on the board, which a resume must not reopen;
// a failed read counts as finished.
func (h *ActivityStore) workDone(ctx context.Context, name string) bool {
	if h.Router.Items == nil {
		return false
	}
	ws, err := h.Router.Items.WorkStateByVessel(ctx, name)
	return err != nil || ws == string(moduleapi.WorkDone)
}

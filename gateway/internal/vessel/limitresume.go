package vessel

import (
	"context"
	"errors"
	"log/slog"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
)

// PromptSourceLimitResume tags the prompt that continues a chat once its usage limit reset.
const PromptSourceLimitResume = "limit-resume"

// LimitResumePromptOpening opens that prompt; the chat stream recognises its echo by it.
const LimitResumePromptOpening = "Your usage limit has reset"

// LimitResumePrompt is the whole prompt.
const LimitResumePrompt = LimitResumePromptOpening + ". Continue the task from where the limit stopped you; " +
	"check what already ran before redoing any of it."

const limitResumeTick = 30 * time.Second

// errNotDue drops a resume the live vessel no longer owes, without queueing anything.
var errNotDue = errors.New("limit resume: not due")

// RunLimitResumes continues every chat whose usage-limit resume is due, until ctx ends; run it on the leader.
func (r *Router) RunLimitResumes(ctx context.Context) {
	t := time.NewTicker(limitResumeTick)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		var list poseidonv1alpha1.VesselList
		if err := r.K8s.List(ctx, &list, client.InNamespace(r.Namespace)); err != nil {
			slog.WarnContext(ctx, "limit resume: list vessels failed", "err", err)
			continue
		}
		now := time.Now()
		for i := range list.Items {
			if len(dueLimitResumes(&list.Items[i], now)) > 0 {
				r.QueueLimitResumes(ctx, list.Items[i].Name, now)
			}
		}
	}
}

// dueLimitResumes are the chats of v still on their usage limit whose resume time has come.
func dueLimitResumes(v *poseidonv1alpha1.Vessel, now time.Time) []string {
	var out []string
	for id, c := range v.Status.Chats {
		if !c.End && c.Limit != "" && c.LimitResumeAt != nil && !c.LimitResumeAt.After(now) {
			out = append(out, id)
		}
	}
	return out
}

// QueueLimitResumes continues each due chat of vessel name: one prompt queued in the same write that
// clears its resume. A failed, profiled, reassigned or finished vessel is cleared without one; a paused
// owner leaves it due for the next tick.
func (r *Router) QueueLimitResumes(ctx context.Context, name string, now time.Time) {
	var v poseidonv1alpha1.Vessel
	if err := r.K8s.Get(ctx, client.ObjectKey{Namespace: r.Namespace, Name: name}, &v); err != nil {
		return
	}
	if v.Status.Phase == poseidonv1alpha1.VesselPhaseFailed || v.Spec.Profile != "" {
		r.dropLimitResumes(ctx, name)
		return
	}
	if r.Items != nil {
		ws, err := r.Items.WorkStateByVessel(ctx, name)
		if err != nil {
			slog.WarnContext(ctx, "limit resume: read the work state failed", "vessel", name, "err", err)
			return
		}
		if ws == string(moduleapi.WorkDone) {
			r.dropLimitResumes(ctx, name)
			return
		}
	}
	for _, chat := range dueLimitResumes(&v, now) {
		stamp := metav1.NewTime(now)
		err := r.enqueueTaken(ctx, name, toChat(chat), true, func(cur *poseidonv1alpha1.Vessel) (poseidonv1alpha1.QueuedPrompt, error) {
			c, ok := cur.Chat(chat)
			if !ok || c.Limit == "" || c.LimitResumeAt == nil || c.LimitResumeAt.After(now) ||
				cur.Status.Phase == poseidonv1alpha1.VesselPhaseFailed || cur.Spec.Profile != "" {
				return poseidonv1alpha1.QueuedPrompt{}, errNotDue
			}
			cur.UpdateChat(chat, func(c *poseidonv1alpha1.VesselChat) bool {
				c.LimitResumedAt = &stamp
				return true
			})
			return poseidonv1alpha1.QueuedPrompt{Prompt: LimitResumePrompt, Source: PromptSourceLimitResume}, nil
		})
		switch {
		case errors.Is(err, errNotDue):
		case errors.Is(err, ErrCredentialsRequired):
			r.dropLimitResumes(ctx, name)
			return
		case err != nil:
			slog.WarnContext(ctx, "limit resume: queue failed", "vessel", name, "chat", chat, "err", err)
		default:
			r.Metrics.RecordPromptDelivered(ctx, PromptSourceLimitResume, "queued")
		}
	}
}

// dropLimitResumes clears every scheduled limit resume of vessel name.
func (r *Router) dropLimitResumes(ctx context.Context, name string) {
	if err := r.updateStatus(ctx, name, func(v *poseidonv1alpha1.Vessel) (bool, error) {
		return v.Status.ClearLimitResumes(), nil
	}); err != nil {
		slog.WarnContext(ctx, "limit resume: clear failed", "vessel", name, "err", err)
	}
}

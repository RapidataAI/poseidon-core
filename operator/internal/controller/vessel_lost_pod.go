package controller

import (
	"context"
	"slices"
	"strconv"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/uuid"
	"k8s.io/client-go/util/retry"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	logf "sigs.k8s.io/controller-runtime/pkg/log"

	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"
	"github.com/RapidataAI/poseidon-core/pkg/chatsession"
	"github.com/RapidataAI/poseidon-core/pkg/obs"
)

// sleepLostPod parks a vessel whose pod ended without the operator asking. Work the pod cut off
// (a turn in flight, or an opening prompt that never finished one) is resumed from the PVC with a
// prompt telling the agent to carry on, within the evict-resume budget; anything else just sleeps.
func (r *VesselReconciler) sleepLostPod(ctx context.Context, vessel *poseidonv1alpha1.Vessel, reason string, oomAt *metav1.Time) (ctrl.Result, error) {
	if oomAt == nil {
		oomAt = vessel.Status.LastOOMKillTime
	}
	if resumed, err := r.resumeInterrupted(ctx, vessel, reason, chatsession.ResumePrompt, oomAt); err != nil || resumed {
		return ctrl.Result{}, err
	}
	logf.FromContext(ctx).Info("cli pod stopped, sleeping", "vessel", vessel.Name, "reason", reason)
	var extra []func()
	if oomAt != nil {
		extra = append(extra, func() { vessel.Status.LastOOMKillTime = oomAt })
	}
	return r.updatePhase(ctx, vessel, poseidonv1alpha1.VesselPhaseSleeping, reason, extra...)
}

// resumeInterrupted queues prompt into every chat the lost pod cut off, and reports false when it cut
// off none or the evict-resume budget is spent.
func (r *VesselReconciler) resumeInterrupted(ctx context.Context, vessel *poseidonv1alpha1.Vessel, reason, prompt string,
	oomAt *metav1.Time) (bool, error) {
	log := logf.FromContext(ctx)
	sessions := interruptedPanes(vessel)
	if len(sessions) == 0 {
		return false, nil
	}
	allowed, windowStart, count := evictResumeState(vessel, time.Now())
	if !allowed {
		log.Info("cli pod lost mid-turn but the resume budget is exhausted", "vessel", vessel.Name, "reason", reason)
		return false, nil
	}
	log.Info("cli pod lost mid-turn, resuming from PVC", "vessel", vessel.Name,
		"reason", reason, "resumeCount", count, "sessions", len(sessions))
	if vessel.Annotations == nil {
		vessel.Annotations = map[string]string{}
	}
	vessel.Annotations[evictResumeWindowAnnotation] = windowStart
	vessel.Annotations[evictResumeCountAnnotation] = strconv.Itoa(count)
	if err := r.Update(ctx, vessel); err != nil {
		return false, err
	}
	return true, r.queueResume(ctx, vessel, sessions, prompt, oomAt)
}

// queueResume sleeps the vessel with one resume prompt queued per interrupted session, which
// pendingDeliveryWake turns into a wake. A full Update, never a merge patch: the queue is a list.
func (r *VesselReconciler) queueResume(ctx context.Context, vessel *poseidonv1alpha1.Vessel, sessions []string,
	prompt string, oomAt *metav1.Time) error {
	if err := r.pruneExposureRoutes(ctx, vessel); err != nil {
		return err
	}
	from := vessel.Status.Phase
	key := client.ObjectKeyFromObject(vessel)
	if err := retry.RetryOnConflict(retry.DefaultRetry, func() error {
		var cur poseidonv1alpha1.Vessel
		if err := r.readVessel(ctx, key, &cur); err != nil {
			return err
		}
		now := metav1.Now()
		for _, s := range sessions {
			if !resumeQueued(cur.Status.PendingPrompts, s) {
				cur.Status.PendingPrompts = append(cur.Status.PendingPrompts, poseidonv1alpha1.QueuedPrompt{
					ID:         string(uuid.NewUUID()),
					Prompt:     prompt,
					Source:     chatsession.PromptSourceResume,
					SessionKey: s,
					QueuedAt:   now,
				})
			}
		}
		cur.Status.Phase = poseidonv1alpha1.VesselPhaseSleeping
		cur.Status.ClearBusyActivity(now)
		cur.Status.SchedulingIssue = nil
		cur.Status.LastActivityTime = &now
		if oomAt != nil {
			cur.Status.LastOOMKillTime = oomAt
		}
		if err := r.Status().Update(ctx, &cur); err != nil {
			return err
		}
		cur.DeepCopyInto(vessel)
		return nil
	}); err != nil {
		return err
	}
	r.Metrics.RecordVesselTransition(ctx, string(from), string(poseidonv1alpha1.VesselPhaseSleeping), obs.ReasonEvictResume)
	r.traceTransition(ctx, vessel, from, poseidonv1alpha1.VesselPhaseSleeping, obs.ReasonEvictResume)
	return nil
}

// interruptedPanes are the panes of the chats a lost pod cut off.
func interruptedPanes(vessel *poseidonv1alpha1.Vessel) []string {
	ids := vessel.InterruptedChats()
	panes := make([]string, 0, len(ids))
	for _, id := range ids {
		c, _ := vessel.Chat(id)
		panes = append(panes, c.Session)
	}
	return panes
}

// resumeQueued keeps a second loss before the wake from queueing the same nudge twice.
func resumeQueued(queue []poseidonv1alpha1.QueuedPrompt, session string) bool {
	return slices.ContainsFunc(queue, func(p poseidonv1alpha1.QueuedPrompt) bool {
		return p.Source == chatsession.PromptSourceResume && p.SessionKey == session
	})
}

func (r *VesselReconciler) readVessel(ctx context.Context, key client.ObjectKey, v *poseidonv1alpha1.Vessel) error {
	if r.APIReader != nil {
		return r.APIReader.Get(ctx, key, v)
	}
	return r.Get(ctx, key, v)
}

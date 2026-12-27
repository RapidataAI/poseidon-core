package controller

import (
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"
)

// A queued prompt or run holds a long-idle pod and wakes a sleeping one. The two
// decisions are mirrors: a state both asleep-able and wake-worthy is the flap.
func TestPendingDeliveryBlocksSleepAndWakes(t *testing.T) {
	for _, tc := range []struct {
		name    string
		prompts []poseidonv1alpha1.QueuedPrompt
		runs    []poseidonv1alpha1.QueuedRun
		pending bool
	}{
		{name: "empty queue"},
		{name: "queued prompt", prompts: []poseidonv1alpha1.QueuedPrompt{{ID: "p1", Prompt: "hi"}}, pending: true},
		{name: "queued run", runs: []poseidonv1alpha1.QueuedRun{{RunID: 42, QueuedAt: metav1.Now()}}, pending: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stale := metav1.NewTime(time.Now().Add(-2 * time.Hour))
			v := &poseidonv1alpha1.Vessel{
				Spec: poseidonv1alpha1.VesselSpec{Harness: "claude", TimeoutMinutes: 30},
				Status: poseidonv1alpha1.VesselStatus{LastActivityTime: &stale,
					PendingPrompts: tc.prompts, PendingRuns: tc.runs},
			}
			if !idleExpired(v) {
				t.Fatal("the long-idle vessel must still be idle-expired")
			}
			if got := pendingDeliveryBlocksSleep(v); got != tc.pending {
				t.Errorf("blocks sleep = %v, want %v", got, tc.pending)
			}
			v.Status.Phase = poseidonv1alpha1.VesselPhaseSleeping
			wake := pendingDeliveryWake(v)
			if wake != tc.pending {
				t.Errorf("wakes = %v, want %v", wake, tc.pending)
			}
			if wake && !pendingDeliveryBlocksSleep(v) {
				t.Fatal("a vessel the queue wakes must not also be allowed to sleep")
			}
		})
	}
}

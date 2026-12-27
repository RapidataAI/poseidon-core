package controller

import (
	"context"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"
	"github.com/RapidataAI/poseidon-core/pkg/k8stest"
)

// Env resolves at container creation, so a pod wedged on a deleted credential must be replaced once a
// repairer re-pointed its ref; a healthy pod, or one no repairer changed, never is.
func TestRecycleIfCredentialWedged(t *testing.T) {
	wedged := corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: "CreateContainerConfigError"}}
	for _, tc := range []struct {
		name     string
		phase    corev1.PodPhase
		state    corev1.ContainerState
		repaired bool
		recycle  bool
	}{
		{"wedged on a deleted credential", corev1.PodPending, wedged, true, true},
		{"wedged, but no repairer changed the spec", corev1.PodPending, wedged, false, false},
		{"running", corev1.PodRunning, corev1.ContainerState{Running: &corev1.ContainerStateRunning{}}, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			vessel := &poseidonv1alpha1.Vessel{ObjectMeta: metav1.ObjectMeta{Name: "session-1", Namespace: "poseidon"}}
			pod := &corev1.Pod{
				ObjectMeta: metav1.ObjectMeta{Name: "session-1", Namespace: "poseidon"},
				Status: corev1.PodStatus{Phase: tc.phase,
					ContainerStatuses: []corev1.ContainerStatus{{Name: "agent", State: tc.state}}},
			}
			fc := k8stest.NewClient(vessel, pod)
			repair := func(context.Context, client.Client, *poseidonv1alpha1.Vessel) (bool, error) { return tc.repaired, nil }
			r := &VesselReconciler{Client: fc, Scheme: fc.Scheme(), CredentialRepairers: []CredentialRepairer{repair}}

			recycled, err := r.recycleIfCredentialWedged(context.Background(), vessel, pod)
			if err != nil || recycled != tc.recycle {
				t.Fatalf("recycle = (%v, %v), want (%v, nil)", recycled, err, tc.recycle)
			}
			var still corev1.Pod
			exists := fc.Get(context.Background(), client.ObjectKey{Namespace: "poseidon", Name: "session-1"}, &still) == nil
			if exists == tc.recycle {
				t.Fatalf("pod exists = %v after recycle = %v", exists, tc.recycle)
			}
		})
	}
}

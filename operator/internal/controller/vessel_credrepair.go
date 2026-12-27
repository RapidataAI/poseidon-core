package controller

import (
	"context"
	"fmt"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/errors"
	"sigs.k8s.io/controller-runtime/pkg/client"
	logf "sigs.k8s.io/controller-runtime/pkg/log"

	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"
)

// CredentialRepairer re-points a Vessel's credential refs whose keys are gone, reporting whether it updated the spec.
type CredentialRepairer = func(ctx context.Context, c client.Client, vessel *poseidonv1alpha1.Vessel) (bool, error)

// repairCredentials runs every repairer before a pod is built; a pod's env is fixed at creation.
func (r *VesselReconciler) repairCredentials(ctx context.Context, vessel *poseidonv1alpha1.Vessel) (bool, error) {
	changed := false
	for _, repair := range r.CredentialRepairers {
		ok, err := repair(ctx, r.Client, vessel)
		if err != nil {
			return changed, err
		}
		changed = changed || ok
	}
	return changed, nil
}

// recycleIfCredentialWedged rebuilds a pod that is stuck because it mounts a
// Secret key that no longer exists, and reports whether it deleted the pod.
//
// Repairing the spec at build time only helps pods not yet built. A pod that
// was already created against a since-deleted token is unrecoverable in place:
// env is resolved at container creation, so the kubelet reports
// CreateContainerConfigError and retries the same doomed config indefinitely
// while the Vessel sits in Running with a pod that will never be ready. The
// only fix is a new pod, and the session's workspace and conversation are on
// the PVC, so deleting this one costs nothing but the boot.
//
// The delete is gated on the repair having actually changed the spec, which is
// what keeps this from becoming a crash loop: once the pin names a live entry,
// repair reports no change and a pod still wedged for some unrelated reason is
// left alone for a human to look at.
func (r *VesselReconciler) recycleIfCredentialWedged(ctx context.Context, vessel *poseidonv1alpha1.Vessel, pod *corev1.Pod) (bool, error) {
	if !waitingOnContainerConfig(pod) {
		return false, nil
	}
	repaired, err := r.repairCredentials(ctx, vessel)
	if !repaired {
		return false, err
	}
	logf.FromContext(ctx).Info("recycling pod wedged on a deleted credential",
		"vessel", vessel.Name, "pod", pod.Name)
	if err := r.Delete(ctx, pod); err != nil && !errors.IsNotFound(err) {
		return false, fmt.Errorf("recycling wedged pod %s: %w", pod.Name, err)
	}
	return true, err
}

// waitingOnContainerConfig reports whether any container is blocked resolving
// its env/volume config — the kubelet's symptom for a SecretKeyRef naming a key
// that isn't in the Secret.
func waitingOnContainerConfig(pod *corev1.Pod) bool {
	for _, cs := range pod.Status.ContainerStatuses {
		if w := cs.State.Waiting; w != nil && w.Reason == "CreateContainerConfigError" {
			return true
		}
	}
	return false
}

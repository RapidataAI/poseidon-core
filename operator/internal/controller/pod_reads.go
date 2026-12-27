package controller

import (
	"context"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/errors"
	"sigs.k8s.io/controller-runtime/pkg/client"

	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"
)

// The informer cache lags the API server, and a cli vessel's deterministic pod
// name makes that lag destructive. Right after a wake creates the pod, the next
// pass (enqueued by the Create itself) can read the Vessel as still Sleeping
// with its prompt queued, and the pod as NotFound or as the previous pod's
// Failed copy. Acting on any of those deletes or abandons the new pod, and the
// wake that follows recreates it into the same race. So every destructive
// decision goes through these helpers: phaseIsCurrent before the wake path
// acts, livePod before concluding the pod is gone, deletePodExact to delete it.

// livePod reads a pod from the API server, bypassing the informer cache. It
// falls back to the cached client when no APIReader is wired.
func (r *VesselReconciler) livePod(ctx context.Context, key client.ObjectKey, pod *corev1.Pod) error {
	if r.APIReader != nil {
		return r.APIReader.Get(ctx, key, pod)
	}
	return r.Get(ctx, key, pod)
}

// podTerminal reports a phase the Running branch acts on by sleeping or failing
// the vessel, which is why the cached copy is re-read before trusting it.
func podTerminal(pod *corev1.Pod) bool {
	return pod.Status.Phase == corev1.PodFailed || pod.Status.Phase == corev1.PodSucceeded
}

// deletePodExact deletes pod only if the name still belongs to the same UID.
// stale reports that it now belongs to a newer pod, which was left alone.
func (r *VesselReconciler) deletePodExact(ctx context.Context, pod *corev1.Pod) (stale bool, err error) {
	var opts []client.DeleteOption
	if pod.UID != "" {
		uid := pod.UID
		opts = append(opts, client.Preconditions{UID: &uid})
	}
	switch err := r.Delete(ctx, pod, opts...); {
	case err == nil, errors.IsNotFound(err):
		return false, nil
	case errors.IsConflict(err):
		return true, nil
	default:
		return false, err
	}
}

// phaseIsCurrent reports whether the API server agrees with the cached phase.
func (r *VesselReconciler) phaseIsCurrent(ctx context.Context, vessel *poseidonv1alpha1.Vessel) (bool, error) {
	if r.APIReader == nil {
		return true, nil
	}
	var live poseidonv1alpha1.Vessel
	if err := r.APIReader.Get(ctx, client.ObjectKeyFromObject(vessel), &live); err != nil {
		if errors.IsNotFound(err) {
			return false, nil
		}
		return false, err
	}
	return live.Status.Phase == vessel.Status.Phase, nil
}

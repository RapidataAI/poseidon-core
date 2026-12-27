package controller

// Run dispatch for the write-run loop (docs/design/write-access.md). The
// gateway starts a run (spends the grant unit, moves the row to 'running') and
// appends its id to Vessel.Status.PendingRuns; the operator — the only
// component holding pods/exec — drains that queue here by nudging the runner
// sidecar, which then collects the script and its per-run credentials itself
// over /runner/claim. The nudge carries no authority and no payload: a signal
// only tells the runner "ask the gateway now", and the claim is still
// authenticated by the runner's own token and hash-verified by the runner.
//
// Dispatch is AT-MOST-ONCE, the mirror of drainEndedChats and the opposite
// of drainPromptQueue's verified at-least-once: the queue is cleared in one
// status update BEFORE the nudge, so a crash or a failed exec can lose a
// dispatch but can never replay one. That asymmetry is deliberate — a lost
// prompt is retyped, while a replayed dispatch against a run whose completion
// report went missing would re-execute an approved script, which is the one
// thing the write-run loop must never do twice. The loss is bounded twice
// over: the runner claims once at boot (covering the pod/sidecar restarts
// that eat most nudges), and the gateway sweeper fails any started run whose
// report never arrives.

import (
	"context"
	"fmt"

	corev1 "k8s.io/api/core/v1"
	logf "sigs.k8s.io/controller-runtime/pkg/log"

	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"
)

// runnerNudgeScript tells the resident runner (PID 1 in its container) to claim
// now. SIGUSR1 is the runner's one control input (cmd/poseidon-runner watches
// for it); a duplicate or stray nudge is harmless because the gateway's claim
// is consuming — at worst the runner hears "204, nothing to do".
const runnerNudgeScript = "kill -USR1 1"

// drainRunQueue dispatches any queued write-runs to the vessel's runner sidecar
// and reports whether it processed anything. One nudge covers every queued
// entry: the runner drains claims until the gateway answers 204, so the ids in
// the queue are for the log line, not the wire.
func (r *VesselReconciler) drainRunQueue(ctx context.Context, vessel *poseidonv1alpha1.Vessel, pod *corev1.Pod) (bool, error) {
	if len(vessel.Status.PendingRuns) == 0 {
		return false, nil
	}
	log := logf.FromContext(ctx)

	// Commit the dequeue BEFORE the nudge (at-most-once) — see the file comment.
	// Status().Update, not patchStatus: PendingRuns is a list, and a merge
	// patch would silently drop an entry the gateway appended while we act; the
	// conflict retries the reconcile with the fresh queue instead.
	pending := vessel.Status.PendingRuns
	vessel.Status.PendingRuns = nil
	if err := r.Status().Update(ctx, vessel); err != nil {
		return false, fmt.Errorf("clearing run-dispatch queue: %w", err)
	}

	ids := make([]int64, 0, len(pending))
	for _, q := range pending {
		ids = append(ids, q.RunID)
	}
	if err := r.execInContainer(ctx, pod.Namespace, pod.Name, runnerContainerName, runnerNudgeScript); err != nil {
		// Dropped, per at-most-once. Not silent, and not fatal: a runner that
		// wasn't up to hear this claims at boot anyway, and a run nobody claims
		// is failed by the gateway sweeper — never executed twice.
		log.Error(err, "run dispatch: nudge failed; dropped (at-most-once — boot claim or sweeper recovers)",
			"vessel", vessel.Name, "runs", ids)
		return true, nil
	}
	log.Info("run dispatch: nudged runner", "vessel", vessel.Name, "runs", ids)
	return true, nil
}

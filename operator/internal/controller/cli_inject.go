package controller

// Prompt delivery for cli-mode vessels: Pending -> Submitted (written before exec) -> Observed (dequeued).
// Retries after an ambiguous failure read durable PVC receipts via harness.ConfirmScript before re-delivering.

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes/scheme"
	"k8s.io/client-go/tools/remotecommand"
	clientexec "k8s.io/client-go/util/exec"
	"sigs.k8s.io/controller-runtime/pkg/client"
	logf "sigs.k8s.io/controller-runtime/pkg/log"

	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"
	"github.com/RapidataAI/poseidon-core/pkg/harness"
	"github.com/RapidataAI/poseidon-core/pkg/obs"
)

const (
	cliInjectContainer = "agent"
	cliChatTitleBin    = "poseidon-chat-title.sh"
)

func vesselHarness(vessel *poseidonv1alpha1.Vessel) (harness.Harness, error) {
	h, err := harness.For(string(vessel.Spec.Harness))
	if err != nil {
		return nil, fmt.Errorf("%w: %v", errHarnessUnknown, err)
	}
	return h, nil
}

func cliChatTitleScript(sessionKey string, images []poseidonv1alpha1.QueuedImage) string {
	var b strings.Builder
	b.WriteString(cliChatTitleBin + " " + shSingleQuote(sessionKey))
	for _, img := range images {
		b.WriteString(" " + shSingleQuote(img.Path))
	}
	return b.String()
}

// cliRetitleScript uses an env var rather than a flag so older helpers safely no-op on their once-only marker.
func cliRetitleScript(sessionKey string) string {
	return "POSEIDON_TITLE_MODE=retitle " + cliChatTitleBin + " " + shSingleQuote(sessionKey)
}

func shSingleQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

func isSafeImageID(id string) bool {
	if id == "" || len(id) > 128 {
		return false
	}
	for i := range len(id) {
		switch c := id[i]; {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9', c == '-':
		default:
			return false
		}
	}
	return true
}

// cliFetchImagesScript builds best-effort attachment fetches spliced into Delivery.Setup (errors must not abort set -e).
func cliFetchImagesScript(images []poseidonv1alpha1.QueuedImage) string {
	if len(images) == 0 {
		return ""
	}
	var b strings.Builder
	for _, img := range images {
		if !isSafeImageID(img.ID) {
			continue
		}
		p := shSingleQuote(img.Path)
		fmt.Fprintf(&b, "mkdir -p \"$(dirname %s)\"\n", p)
		fmt.Fprintf(&b,
			`curl -sf --connect-timeout 15 --max-time 600 -H "Authorization: Bearer ${POSEIDON_AUTH_TOKEN}" -H "X-Poseidon-Vessel: ${POSEIDON_VESSEL_NAME}" "${POSEIDON_GATEWAY_URL%%/}/agent/image/%s" -o %s || echo "poseidon: file fetch failed: %s" >&2`+"\n",
			img.ID, p, img.ID)
	}
	return b.String()
}

func deliveryFor(h harness.Harness, vessel *poseidonv1alpha1.Vessel, p poseidonv1alpha1.QueuedPrompt) harness.Delivery {
	var chat poseidonv1alpha1.VesselChat
	if id, ok := vessel.ChatOfSession(p.SessionKey); ok {
		chat, _ = vessel.Chat(id)
	}
	forkFrom, forkAt := "", ""
	if f, ok := h.(harness.Forker); ok && f.Forks() {
		if src, at, ok := chat.ForkSource(); ok {
			forkFrom, forkAt = h.Session(src).Workdir, at
		}
	}
	rewindNonce, rewindAt := "", ""
	if r, ok := h.(harness.Rewinder); ok && r.Rewinds() {
		rewindNonce, rewindAt, _ = chat.RewindTo()
	}
	d := harness.Delivery{
		RewindNonce: rewindNonce,
		RewindAt:    rewindAt,
		Session:     h.Session(p.SessionKey),
		ForkFrom:    forkFrom,
		ForkAt:      forkAt,
		ID:          p.ID,
		Setup:       cliFetchImagesScript(p.Images),
		// Called after the attempt has been counted, so equality means this is
		// the try decidePrompt will not follow with another.
		LastAttempt: p.Attempts >= maxDeliveryAttempts,
	}
	if chat.Model != nil {
		d.Model, d.HasModel = *chat.Model, true
	}
	if chat.Effort != nil {
		d.Effort, d.HasEffort = string(*chat.Effort), true
	}
	return d
}

// failDelivery puts the chat in p's pane into "needs you" for a prompt it will never get.
func failDelivery(vessel *poseidonv1alpha1.Vessel, p poseidonv1alpha1.QueuedPrompt) {
	if id, ok := vessel.ChatOfSession(p.SessionKey); ok {
		vessel.SetDeliveryFailed(id, undeliveredPromptReason(p.Prompt), p, metav1.Now())
	}
}

func promptRef(h harness.Harness, session harness.Session, p poseidonv1alpha1.QueuedPrompt) obs.PromptRef {
	return obs.PromptRef{
		Source:  p.Source,
		ID:      p.ID,
		Attempt: int(p.Attempts),
		Harness: h.Name(),
		Session: session.Name,
	}
}

// abandonReason names which of the two backstops retired the entry — the
// attempt counter, or the wall clock that exists for the counter being lost.
func abandonReason(p poseidonv1alpha1.QueuedPrompt, now time.Time) string {
	if staleDelivery(p, now) {
		return "max-age"
	}
	return "max-attempts"
}

// errTmuxNotReady signals the agent's session isn't live yet, so the caller
// should requeue without consuming the queue.
var errTmuxNotReady = errors.New("agent tmux session not ready")

// errHarnessUnknown: spec.harness names no harness this operator knows; queued work waits for it.
var errHarnessUnknown = errors.New("spec.harness is not a harness this operator knows")

// readinessPatience is how long a queue may sit behind a failing readiness gate
// before the deferral is logged at Info; any honest cold boot finishes sooner.
const readinessPatience = 2 * time.Minute

// deferredTooLong reports whether the oldest queued entry has waited past
// readinessPatience, and when it was queued. Zero QueuedAt entries are skipped.
func deferredTooLong(queue []poseidonv1alpha1.QueuedPrompt, now time.Time) (bool, time.Time) {
	var oldest time.Time
	for _, p := range queue {
		if p.QueuedAt.IsZero() {
			continue
		}
		if oldest.IsZero() || p.QueuedAt.Time.Before(oldest) {
			oldest = p.QueuedAt.Time
		}
	}
	return !oldest.IsZero() && now.Sub(oldest) > readinessPatience, oldest
}

// maxReadinessWait bounds how long a queue may wait on a pod whose session never opened;
// deferring costs no attempt, so without it the queue holds the pod awake for good.
const maxReadinessWait = 15 * time.Minute

// errBootFailed signals a pod whose session will never open, so the caller fails the pod.
var errBootFailed = errors.New("agent session can never open")

func isErrBootFailed(err error) bool { return errors.Is(err, errBootFailed) }

// readinessExpired reports, for a pod whose session just failed its readiness check, whether
// the queue has waited maxReadinessWait on this pod: the session will not open.
func readinessExpired(pod *corev1.Pod, queue []poseidonv1alpha1.QueuedPrompt, now time.Time) bool {
	if len(queue) == 0 {
		return false
	}
	var oldest time.Time
	for _, p := range queue {
		if !p.QueuedAt.IsZero() && (oldest.IsZero() || p.QueuedAt.Time.Before(oldest)) {
			oldest = p.QueuedAt.Time
		}
	}
	since := pod.CreationTimestamp.Time
	if oldest.After(since) {
		since = oldest
	}
	return now.Sub(since) > maxReadinessWait
}

func agentExited(pod *corev1.Pod) bool {
	if len(pod.Spec.Containers) == 0 {
		return false
	}
	for _, cs := range pod.Status.ContainerStatuses {
		if cs.Name == pod.Spec.Containers[0].Name {
			return cs.State.Terminated != nil
		}
	}
	return false
}

// isErrTmuxNotReady wraps errors.Is because vessel_controller.go aliases errors to apierrors.
func isErrTmuxNotReady(err error) bool {
	return errors.Is(err, errTmuxNotReady)
}

// isErrHarnessUnknown reports whether err is the errHarnessUnknown sentinel.
func isErrHarnessUnknown(err error) bool {
	return errors.Is(err, errHarnessUnknown)
}

const (
	maxDeliveryAttempts       = 8
	maxDeliveryImageAllowance = 60 * time.Minute
	undeliveredEchoRunes      = 280
)

// maxDeliveryAge is a wall-clock backstop (2x max attempts * timeout) derived from QueuedAt in case Attempts is lost.
func maxDeliveryAge(p poseidonv1alpha1.QueuedPrompt) time.Duration {
	return 2 * maxDeliveryAttempts * deliveryTimeoutFor(p.Images)
}

func deliveryTimeoutFor(images []poseidonv1alpha1.QueuedImage) time.Duration {
	return execDeliveryTimeout + min(time.Duration(len(images))*execDeliveryImageAllowance, maxDeliveryImageAllowance)
}

// undeliveredPromptReason formats the "needs you" banner echoing the abandoned prompt (rune-safe truncation).
func undeliveredPromptReason(prompt string) string {
	text := strings.TrimSpace(prompt)
	if r := []rune(text); len(r) > undeliveredEchoRunes {
		text = strings.TrimSpace(string(r[:undeliveredEchoRunes])) + "…"
	}
	if text == "" {
		return "This message could not be delivered to the agent session, so it was never sent. Please send it again."
	}
	return "This message could not be delivered to the agent session, so it was never sent — please send it again:\n\n" + text
}

type promptDecision string

const (
	decideDrop      promptDecision = "drop"
	decideConfirmed promptDecision = "confirmed"
	decideAbandon   promptDecision = "abandon"
	decideDeliver   promptDecision = "deliver"
)

// decidePrompt enforces delivery priority: already-delivered wins, then confirm Submitted entries by reading, then retry cap/age.
func decidePrompt(p poseidonv1alpha1.QueuedPrompt, now time.Time, landed func() bool) promptDecision {
	if p.Delivered() {
		return decideDrop
	}
	if p.NeedsConfirmation() && landed() {
		return decideConfirmed
	}
	if p.Attempts >= maxDeliveryAttempts || staleDelivery(p, now) {
		return decideAbandon
	}
	return decideDeliver
}

// staleDelivery retires only Submitted entries (never untouched Pending entries) past maxDeliveryAge.
func staleDelivery(p poseidonv1alpha1.QueuedPrompt, now time.Time) bool {
	return p.NeedsConfirmation() && !p.QueuedAt.IsZero() && now.Sub(p.QueuedAt.Time) > maxDeliveryAge(p)
}

// publishedQueue builds the mid-pass PendingPrompts snapshot so dropped entries cannot return on tail-commit conflict.
func publishedQueue(kept, queue []poseidonv1alpha1.QueuedPrompt, i int) []poseidonv1alpha1.QueuedPrompt {
	return append(slices.Clip(kept), queue[i:]...)
}

func (r *VesselReconciler) promptLanded(
	ctx context.Context, h harness.Harness, pod *corev1.Pod, p poseidonv1alpha1.QueuedPrompt,
) bool {
	script := h.ConfirmScript(p.ID)
	if script == "" {
		return false
	}
	return r.execInPod(ctx, pod.Namespace, pod.Name, script) == nil
}

// receiptUnwritable reports exit ReceiptUnwritableExit: prompt landed, only receipt failed — never retry.
func receiptUnwritable(err error) bool {
	var exitErr clientexec.ExitError
	return errors.As(err, &exitErr) && exitErr.ExitStatus() == harness.ReceiptUnwritableExit
}

type execError struct {
	msg    string
	err    error
	stderr string
}

func (e *execError) Error() string {
	if e.stderr == "" {
		return fmt.Sprintf("%s: %v", e.msg, e.err)
	}
	return fmt.Sprintf("%s: %v (stderr: %s)", e.msg, e.err, e.stderr)
}

func (e *execError) Unwrap() error { return e.err }

func deliveryFailure(err error) obs.DeliveryFailure {
	f := obs.DeliveryFailure{}
	if exitErr, ok := errors.AsType[clientexec.ExitError](err); ok {
		f.ExitCode = exitErr.ExitStatus()
	}
	var execErr *execError
	if !errors.As(err, &execErr) {
		return f
	}
	for line := range strings.SplitSeq(execErr.stderr, "\n") {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, harness.DiagPrefix+" ") {
			continue
		}
		f.Detail = strings.TrimSpace(strings.TrimPrefix(line, harness.DiagPrefix))
		f.Reason = diagField(f.Detail, "reason")
	}
	return f
}

func diagField(detail, key string) string {
	for field := range strings.FieldsSeq(detail) {
		if after, ok := strings.CutPrefix(field, key+"="); ok {
			return after
		}
	}
	return ""
}

// commitQueue uses Status().Update (never merge patch) so concurrent gateway list appends trigger a retryable conflict.
func (r *VesselReconciler) commitQueue(ctx context.Context, vessel *poseidonv1alpha1.Vessel, what string) error {
	if err := r.Status().Update(ctx, vessel); err != nil {
		return fmt.Errorf("%s: %w", what, err)
	}
	return nil
}

// answerPaneDialog selects a relayed modal dialog option once (never retried; cursor-relative).
func (r *VesselReconciler) answerPaneDialog(ctx context.Context, vessel *poseidonv1alpha1.Vessel, pod *corev1.Pod, h harness.Harness, session harness.Session, p poseidonv1alpha1.QueuedPrompt) {
	log := logf.FromContext(ctx)
	idx := max(int(*p.SelectOption), 0)
	if err := r.execInPod(ctx, pod.Namespace, pod.Name, h.Guard(h.SelectOptionScript(session, idx), p.ID)); err != nil && !receiptUnwritable(err) {
		log.Error(err, "prompt queue: dialog selection failed; dropped (best-effort)", "vessel", vessel.Name, "id", p.ID, "session", session.Name, "index", idx)
		return
	}
	log.Info("prompt queue: dialog answered", "vessel", vessel.Name, "id", p.ID, "session", session.Name, "index", idx)
}

func (r *VesselReconciler) drainPromptQueue(ctx context.Context, vessel *poseidonv1alpha1.Vessel, pod *corev1.Pod) (bool, error) {
	if len(vessel.Status.PendingPrompts) == 0 {
		return false, nil
	}
	h, err := vesselHarness(vessel)
	if err != nil {
		return false, err
	}
	return r.drainPromptQueueWith(ctx, vessel, pod, h)
}

func (r *VesselReconciler) handleControlPrompt(
	ctx context.Context, vessel *poseidonv1alpha1.Vessel, pod *corev1.Pod,
	h harness.Harness, session harness.Session, p poseidonv1alpha1.QueuedPrompt,
) bool {
	log := logf.FromContext(ctx)
	switch {
	case p.Interrupt:
		// Best-effort, never retried: a replayed Escape could abort a newer turn.
		if err := r.execInPod(ctx, pod.Namespace, pod.Name, h.Guard(h.InterruptScript(session), p.ID)); err != nil && !receiptUnwritable(err) {
			log.Error(err, "prompt queue: interrupt failed; dropped (best-effort)", "vessel", vessel.Name, "id", p.ID, "session", session.Name)
		} else {
			log.Info("prompt queue: interrupted", "vessel", vessel.Name, "id", p.ID, "session", session.Name)
		}
		return true
	case p.Approve:
		if err := r.execInPod(ctx, pod.Namespace, pod.Name, h.Guard(h.ApproveScript(session), p.ID)); err != nil && !receiptUnwritable(err) {
			log.Error(err, "prompt queue: plan approval failed; dropped (best-effort)", "vessel", vessel.Name, "id", p.ID, "session", session.Name)
		} else {
			log.Info("prompt queue: plan approved", "vessel", vessel.Name, "id", p.ID, "session", session.Name)
		}
		return true
	case p.SelectOption != nil:
		r.answerPaneDialog(ctx, vessel, pod, h, session, p)
		return true
	case p.Compact:
		if err := r.execInPodWithTimeout(ctx, pod.Namespace, pod.Name, h.Guard(h.CompactScript(session), p.ID), nil, execDeliveryTimeout); err != nil && !receiptUnwritable(err) {
			log.Error(err, "prompt queue: compaction failed; dropped (best-effort)", "vessel", vessel.Name, "id", p.ID, "session", session.Name)
		} else {
			log.Info("prompt queue: compacted", "vessel", vessel.Name, "id", p.ID, "session", session.Name)
		}
		return true
	}
	return false
}

func (r *VesselReconciler) drainPromptQueueWith(ctx context.Context, vessel *poseidonv1alpha1.Vessel, pod *corev1.Pod,
	h harness.Harness) (bool, error) {
	log := logf.FromContext(ctx)

	if err := r.execInPod(ctx, pod.Namespace, pod.Name, h.ReadyScript()); err != nil {
		if readinessExpired(pod, vessel.Status.PendingPrompts, time.Now()) {
			log.Info("prompt queue: agent session will never open; failing the pod", "vessel", vessel.Name, "reason", err.Error())
			return false, errBootFailed
		}
		// Deferring consumes no attempt, so a gate that never opens is otherwise
		// invisible: surface it once the queue has waited past a cold boot.
		if stuck, oldest := deferredTooLong(vessel.Status.PendingPrompts, time.Now()); stuck {
			log.Info("prompt queue: agent session not ready, still deferring", "vessel", vessel.Name, "reason", err.Error(), "oldestQueuedAt", oldest)
		} else {
			log.V(1).Info("prompt queue: agent session not ready, deferring", "vessel", vessel.Name, "reason", err.Error())
		}
		return false, errTmuxNotReady
	}

	// Snapshot queue before mutating status: Status().Update overwrites vessel.Status.PendingPrompts in place.
	queue := append([]poseidonv1alpha1.QueuedPrompt(nil), vessel.Status.PendingPrompts...)
	cancelled := interruptCancellations(queue)

	remaining := make([]poseidonv1alpha1.QueuedPrompt, 0, len(queue))
	blocked := map[string]bool{}
	for i := range queue {
		p := queue[i]
		if p.SessionKey != "" {
			if err := harness.ValidateSessionKey(p.SessionKey); err != nil {
				log.Error(err, "prompt queue: invalid pane; dropping prompt", "vessel", vessel.Name, "id", p.ID, "pane", p.SessionKey)
				failDelivery(vessel, p)
				r.Metrics.RecordPromptDelivered(ctx, p.Source, "dropped")
				continue
			}
		}
		if _, ok := vessel.ChatOfSession(p.SessionKey); !ok {
			log.Info("prompt queue: no chat runs in this pane; dropping prompt", "vessel", vessel.Name, "id", p.ID, "pane", p.SessionKey)
			r.Metrics.RecordPromptDelivered(ctx, p.Source, "dropped")
			continue
		}
		session := h.Session(p.SessionKey)
		if cancelled[i] {
			log.Info("prompt queue: dropped by interrupt", "vessel", vessel.Name, "id", p.ID, "source", p.Source, "session", session.Name)
			r.Metrics.RecordPromptDelivered(ctx, p.Source, "dropped")
			continue
		}
		if blocked[session.Name] {
			remaining = append(remaining, p)
			continue
		}
		if r.handleControlPrompt(ctx, vessel, pod, h, session, p) {
			continue
		}
		switch decidePrompt(p, time.Now(), func() bool { return r.promptLanded(ctx, h, pod, p) }) {
		case decideDrop:
			log.Info("prompt queue: already in the conversation; dequeuing", "vessel", vessel.Name, "id", p.ID, "session", session.Name)
			continue
		case decideConfirmed:
			log.Info("prompt queue: confirmed delivered by an earlier attempt", "vessel", vessel.Name, "id", p.ID, "session", session.Name)
			r.Metrics.RecordPromptDelivered(ctx, p.Source, "delivered")
			continue
		case decideAbandon:
			log.Error(nil, "prompt queue: delivery attempts exhausted; dropping prompt",
				"vessel", vessel.Name, "id", p.ID, "source", p.Source, "session", session.Name, "attempts", p.Attempts)
			r.Tracer.PromptAbandon(ctx, vesselRef(vessel), promptRef(h, session, p), abandonReason(p, time.Now()))
			failDelivery(vessel, p)
			r.Metrics.RecordPromptDelivered(ctx, p.Source, "abandoned")
			continue
		}
		// Persist Submitted and Attempts before exec so crashes or tail-commit conflicts never lose retry state.
		queue[i].Attempts++
		queue[i].State = poseidonv1alpha1.PromptSubmitted
		p.Attempts++
		p.State = poseidonv1alpha1.PromptSubmitted
		vessel.Status.PendingPrompts = publishedQueue(remaining, queue, i)
		if err := r.commitQueue(ctx, vessel, "recording prompt submission"); err != nil {
			return false, err
		}
		deliverCtx, deliverSpan := r.Tracer.PromptDeliver(ctx, vesselRef(vessel), promptRef(h, session, p))
		err := r.execInPodWithTimeout(deliverCtx, pod.Namespace, pod.Name,
			h.DeliverScript(deliveryFor(h, vessel, p)),
			strings.NewReader(p.Prompt), deliveryTimeoutFor(p.Images))
		lostReceipt := receiptUnwritable(err)
		if lostReceipt {
			err = nil
		}
		if err != nil {
			obs.RecordDeliveryRetry(deliverSpan, deliveryFailure(err))
		}
		deliverSpan.End()
		deliverLog := logf.FromContext(deliverCtx)
		if err != nil {
			deliverLog.Info("prompt queue: delivery not confirmed; keeping queued for retry",
				"vessel", vessel.Name, "id", p.ID, "source", p.Source, "session", session.Name, "attempt", p.Attempts,
				"error", err.Error())
			remaining = append(remaining, p)
			blocked[session.Name] = true
			continue
		}
		if lostReceipt {
			// Record Observed immediately before remaining entries: PVC has no receipt, so a tail conflict would double-send.
			deliverLog.Info("prompt queue: delivered, but its receipt could not be written (disk full?); recording on the CR instead",
				"vessel", vessel.Name, "id", p.ID, "source", p.Source, "session", session.Name)
			queue[i].State = poseidonv1alpha1.PromptObserved
			p.State = poseidonv1alpha1.PromptObserved
			vessel.Status.PendingPrompts = publishedQueue(remaining, queue, i)
			if err := r.commitQueue(ctx, vessel, "recording prompt delivery"); err != nil {
				return false, err
			}
		}
		deliverLog.Info("prompt queue: delivered", "vessel", vessel.Name, "id", p.ID, "source", p.Source, "session", session.Name)
		r.Metrics.RecordPromptDelivered(ctx, p.Source, "delivered")
		if !session.Base {
			r.kickChatTitle(pod.Namespace, pod.Name, p.SessionKey, p.Prompt, p.Images)
		}
	}

	if len(remaining) == 0 {
		vessel.Status.PendingPrompts = nil
	} else {
		vessel.Status.PendingPrompts = remaining
	}
	if err := r.commitQueue(ctx, vessel, "updating prompt queue"); err != nil {
		return false, err
	}
	return true, nil
}

const (
	chatTitleTimeout         = 90 * time.Second
	maxVesselTitleAttempts   = 3
	vesselTitleRetryCooldown = 5 * time.Minute
)

type vesselTitleState struct {
	podUID      types.UID
	attempts    int
	inFlight    bool
	lastAttempt time.Time
}

func (r *VesselReconciler) nowForTitle() time.Time {
	if r.titleNow != nil {
		return r.titleNow()
	}
	return time.Now()
}

func (r *VesselReconciler) backgroundContext() context.Context {
	if r.BaseCtx != nil {
		return r.BaseCtx
	}
	return context.Background()
}

func (r *VesselReconciler) canRunTitlePass(stdin string) bool {
	return strings.TrimSpace(stdin) != "" && (r.titleExec != nil || (r.Clientset != nil && r.Config != nil))
}

func (r *VesselReconciler) forgetVesselTitle(key types.NamespacedName) {
	r.titleMu.Lock()
	delete(r.vesselTitles, key)
	r.titleMu.Unlock()
}

// kickChatTitle runs the in-pod title pass for a per-chat session in the background
// so an LLM call never sits on the reconcile path.
func (r *VesselReconciler) kickChatTitle(namespace, podName, sessionKey, prompt string, images []poseidonv1alpha1.QueuedImage) {
	if strings.TrimSpace(sessionKey) == "" {
		return
	}
	r.kickTitlePass(namespace, podName, sessionKey, prompt, images)
}

// kickVesselTitle titles a vessel's default session, capped per pod UID and spaced by cooldown
// so pods that stay untitled (a harness with no title executable) do not loop SPDY execs every reconcile.
func (r *VesselReconciler) kickVesselTitle(pod *corev1.Pod, vessel *poseidonv1alpha1.Vessel) {
	if vessel.Status.Summary != "" || !r.canRunTitlePass(vessel.Spec.Prompt) {
		return
	}
	key := client.ObjectKeyFromObject(vessel)
	now := r.nowForTitle()

	r.titleMu.Lock()
	if r.vesselTitles == nil {
		r.vesselTitles = make(map[types.NamespacedName]vesselTitleState)
	}
	entry := r.vesselTitles[key]
	if entry.podUID != pod.UID {
		entry = vesselTitleState{podUID: pod.UID}
	}
	if entry.inFlight || entry.attempts >= maxVesselTitleAttempts ||
		(entry.attempts > 0 && now.Sub(entry.lastAttempt) < vesselTitleRetryCooldown) {
		r.titleMu.Unlock()
		return
	}
	entry.inFlight = true
	entry.attempts++
	entry.lastAttempt = now
	r.vesselTitles[key] = entry
	r.titleMu.Unlock()

	r.runTitlePassWithDone(pod.Namespace, pod.Name, "", cliChatTitleScript("", vessel.Spec.PromptImages), vessel.Spec.Prompt, func() {
		r.titleMu.Lock()
		if cur, ok := r.vesselTitles[key]; ok && cur.podUID == pod.UID {
			cur.inFlight = false
			cur.lastAttempt = r.nowForTitle()
			r.vesselTitles[key] = cur
		}
		r.titleMu.Unlock()
	})
}

// kickTitlePass titles a conversation from its opening prompt, for kickChatTitle.
func (r *VesselReconciler) kickTitlePass(namespace, podName, sessionKey, prompt string, images []poseidonv1alpha1.QueuedImage) {
	r.runTitlePass(namespace, podName, sessionKey, cliChatTitleScript(sessionKey, images), prompt)
}

// kickRetitle re-titles one conversation from a digest of it — the dashboard's
// refresh button. Unlike the opening-prompt pass it may replace an existing label.
func (r *VesselReconciler) kickRetitle(namespace, podName, sessionKey, digest string) {
	r.runTitlePass(namespace, podName, sessionKey, cliRetitleScript(sessionKey), digest)
}

// runTitlePass is the background exec behind every title pass; failures are best-effort.
func (r *VesselReconciler) runTitlePass(namespace, podName, sessionKey, script, stdin string) {
	r.runTitlePassWithDone(namespace, podName, sessionKey, script, stdin, nil)
}

func (r *VesselReconciler) runTitlePassWithDone(namespace, podName, sessionKey, script, stdin string, onDone func()) {
	if !r.canRunTitlePass(stdin) {
		if onDone != nil {
			onDone()
		}
		return
	}
	execFn := r.titleExec
	if execFn == nil {
		execFn = r.execInPodWithTimeout
	}
	parentCtx := r.backgroundContext()
	go func() {
		defer func() {
			if rec := recover(); rec != nil {
				logf.Log.Error(nil, "title pass: panicked (best-effort, recovered)",
					"pod", podName, "session", sessionKey, "panic", fmt.Sprint(rec))
			}
			if onDone != nil {
				onDone()
			}
		}()
		ctx, cancel := context.WithTimeout(parentCtx, chatTitleTimeout)
		defer cancel()
		if err := execFn(ctx, namespace, podName, script,
			strings.NewReader(stdin), chatTitleTimeout); err != nil {
			logf.Log.V(1).Info("title pass: in-pod run failed (best-effort)",
				"pod", podName, "session", sessionKey, "reason", err.Error())
		}
	}()
}

// staleBusyTimeout clears turns stuck busy past this LastActive window (beats the frontend's 30m cosmetic guard).
const staleBusyTimeout = 15 * time.Minute

func (r *VesselReconciler) sweepStaleBusyActivity(ctx context.Context, vessel *poseidonv1alpha1.Vessel, now metav1.Time) (bool, error) {
	if !vessel.Status.SweepStaleBusy(staleBusyTimeout, now) {
		return false, nil
	}
	if err := r.Status().Update(ctx, vessel); err != nil {
		return false, fmt.Errorf("clearing stale busy activity: %w", err)
	}
	logf.FromContext(ctx).Info("cleared stale busy session activity", "vessel", vessel.Name)
	return true, nil
}

// drainEndedChats kills the panes of ended chats at-most-once: the entries, and the prompts still
// queued for those panes, leave the CR before any kill runs.
func (r *VesselReconciler) drainEndedChats(ctx context.Context, vessel *poseidonv1alpha1.Vessel, pod *corev1.Pod) (bool, error) {
	if !slices.ContainsFunc(slices.Collect(maps.Values(vessel.Status.Chats)), func(c poseidonv1alpha1.VesselChat) bool { return c.End }) {
		return false, nil
	}
	log := logf.FromContext(ctx)
	h, err := vesselHarness(vessel)
	if err != nil {
		log.Error(err, "chat end: holding the entries until the operator knows the harness", "vessel", vessel.Name)
		return false, nil
	}
	ended := map[string]bool{}
	cleared := false
	for id, c := range vessel.Status.Chats {
		if !c.End {
			continue
		}
		if c.Session == "" || id == vessel.Spec.Chat {
			// The vessel's own chat ends only with the vessel: a stray mark is cleared, nothing killed.
			c.End = false
			vessel.Status.Chats[id] = c
			cleared = true
			continue
		}
		ended[c.Session] = true
		delete(vessel.Status.Chats, id)
	}
	if len(ended) == 0 {
		if cleared {
			return false, r.commitQueue(ctx, vessel, "clearing an end mark on the vessel's own chat")
		}
		return false, nil
	}
	kept := vessel.Status.PendingPrompts[:0:0]
	for _, p := range vessel.Status.PendingPrompts {
		if !ended[p.SessionKey] {
			kept = append(kept, p)
		}
	}
	vessel.Status.PendingPrompts = kept
	if err := r.commitQueue(ctx, vessel, "removing ended chats"); err != nil {
		return false, err
	}

	for pane := range ended {
		session := h.Session(pane)
		if session.Base {
			log.Info("chat end: refusing to kill the base pane", "vessel", vessel.Name)
			continue
		}
		if err := r.execInPod(ctx, pod.Namespace, pod.Name, h.KillScript(session)); err != nil {
			log.Error(err, "chat end: kill failed; dropped (at-most-once)", "vessel", vessel.Name, "session", session.Name)
		} else {
			log.Info("chat end: killed", "vessel", vessel.Name, "session", session.Name)
		}
	}
	return true, nil
}

func (r *VesselReconciler) drainRetitles(ctx context.Context, vessel *poseidonv1alpha1.Vessel, pod *corev1.Pod) error {
	if len(vessel.Status.PendingRetitles) == 0 {
		return nil
	}
	pending := vessel.Status.PendingRetitles
	vessel.Status.PendingRetitles = nil
	if err := r.commitQueue(ctx, vessel, "clearing retitle queue"); err != nil {
		return err
	}
	for _, q := range pending {
		r.kickRetitle(pod.Namespace, pod.Name, q.SessionKey, q.Digest)
		logf.FromContext(ctx).Info("retitle: started", "vessel", vessel.Name, "session", q.SessionKey)
	}
	return nil
}

// interruptCancellations marks non-interrupt prompts queued ahead of an interrupt for the same session.
func interruptCancellations(pending []poseidonv1alpha1.QueuedPrompt) []bool {
	cancelled := make([]bool, len(pending))
	for i, p := range pending {
		if !p.Interrupt {
			continue
		}
		for j := range i {
			if !pending[j].Interrupt && pending[j].SessionKey == p.SessionKey {
				cancelled[j] = true
			}
		}
	}
	return cancelled
}

// Every pod-exec is bounded because the reconcile context has no deadline; image allowance matches curl --max-time 600.
const (
	execControlTimeout         = time.Minute
	execDeliveryTimeout        = 3 * time.Minute
	execDeliveryImageAllowance = 10 * time.Minute
)

func (r *VesselReconciler) execInPod(ctx context.Context, namespace, podName, script string) error {
	return r.execInPodWithTimeout(ctx, namespace, podName, script, nil, execControlTimeout)
}

func (r *VesselReconciler) execInContainer(ctx context.Context, namespace, podName, container, script string) error {
	return r.execInContainerWithTimeout(ctx, namespace, podName, container, script, nil, execControlTimeout)
}

func (r *VesselReconciler) execInPodWithTimeout(
	ctx context.Context, namespace, podName, script string, stdin *strings.Reader, timeout time.Duration,
) error {
	return r.execInContainerWithTimeout(ctx, namespace, podName, cliInjectContainer, script, stdin, timeout)
}

// agentExecEnv gives an exec in the agent container the shell environment the entrypoint's processes have (the
// image layers, modules' PATH included), which a pod exec does not inherit.
const agentExecEnv = `f="${POSEIDON_BIN:-/opt/poseidon/bin}/poseidon-env.sh"; [ -r "$f" ] && . "$f"; unset f; `

func (r *VesselReconciler) execInContainerWithTimeout(
	ctx context.Context, namespace, podName, container, script string, stdin *strings.Reader, timeout time.Duration,
) error {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	if container == cliInjectContainer {
		script = agentExecEnv + script
	}

	req := r.Clientset.CoreV1().RESTClient().Post().
		Resource("pods").
		Namespace(namespace).
		Name(podName).
		SubResource("exec").
		VersionedParams(&corev1.PodExecOptions{
			Container: container,
			Command:   []string{"bash", "-c", script},
			Stdin:     stdin != nil,
			Stdout:    true,
			Stderr:    true,
		}, scheme.ParameterCodec)

	executor, err := remotecommand.NewSPDYExecutor(r.Config, "POST", req.URL())
	if err != nil {
		return fmt.Errorf("create exec executor: %w", err)
	}
	const maxExecStderr = 64 << 10
	stderr := &tailBuffer{limit: maxExecStderr}
	opts := remotecommand.StreamOptions{Stdout: io.Discard, Stderr: stderr}
	if stdin != nil {
		opts.Stdin = stdin
	}
	if err := executor.StreamWithContext(ctx, opts); err != nil {
		// Name the deadline explicitly: "context deadline exceeded" buried in a
		// stream error reads like a flaky API server, not a wedged pod.
		if errors.Is(err, context.DeadlineExceeded) {
			return &execError{
				msg:    fmt.Sprintf("exec in pod %s timed out after %s", podName, timeout),
				err:    err,
				stderr: strings.TrimSpace(stderr.String()),
			}
		}
		return &execError{
			msg:    fmt.Sprintf("exec in pod %s", podName),
			err:    err,
			stderr: strings.TrimSpace(stderr.String()),
		}
	}
	return nil
}

// tailBuffer retains the trailing limit bytes written so a noisy pod cannot OOM the operator
// while preserving the final diagnostic line.
type tailBuffer struct {
	mu    sync.Mutex
	limit int
	buf   []byte
}

func (b *tailBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	n := len(p)
	if b.limit <= 0 {
		return n, nil
	}
	if n >= b.limit {
		b.buf = append(b.buf[:0], p[n-b.limit:]...)
		return n, nil
	}
	if overflow := len(b.buf) + n - b.limit; overflow > 0 {
		copy(b.buf, b.buf[overflow:])
		b.buf = b.buf[:len(b.buf)-overflow]
	}
	b.buf = append(b.buf, p...)
	return n, nil
}

func (b *tailBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return string(b.buf)
}

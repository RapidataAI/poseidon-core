package controller

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	clientexec "k8s.io/client-go/util/exec"

	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"
	"github.com/RapidataAI/poseidon-core/pkg/harness"
	"github.com/RapidataAI/poseidon-core/pkg/obs"
)

// The delivery contract in one table. Evidence that the prompt is already in the
// conversation beats everything — including an exhausted attempt count, because
// abandoning a prompt that DID land would tell the user to re-send a message the
// agent already has. An entry handed over on an earlier pass is resolved by
// reading, and only an entry we know did not land is delivered again.
func TestDecidePrompt(t *testing.T) {
	never := func() bool { t.Helper(); t.Error("landed must not be consulted for this entry"); return false }
	now := time.Now()
	queuedAgo := func(d time.Duration) metav1.Time { return metav1.NewTime(now.Add(-d)) }
	textPromptAge := maxDeliveryAge(poseidonv1alpha1.QueuedPrompt{})
	for _, tc := range []struct {
		name   string
		prompt poseidonv1alpha1.QueuedPrompt
		landed func() bool
		want   promptDecision
	}{
		{"fresh entry", poseidonv1alpha1.QueuedPrompt{}, never, decideDeliver},
		{"legacy entry with no state", poseidonv1alpha1.QueuedPrompt{Attempts: 1}, never, decideDeliver},
		{"observed, dequeue never committed",
			poseidonv1alpha1.QueuedPrompt{State: poseidonv1alpha1.PromptObserved}, never, decideDrop},
		{"turn already finished",
			poseidonv1alpha1.QueuedPrompt{State: poseidonv1alpha1.PromptCompleted}, never, decideDrop},
		{"submitted and it landed",
			poseidonv1alpha1.QueuedPrompt{State: poseidonv1alpha1.PromptSubmitted},
			func() bool { return true }, decideConfirmed},
		{"submitted and it did not land",
			poseidonv1alpha1.QueuedPrompt{State: poseidonv1alpha1.PromptSubmitted},
			func() bool { return false }, decideDeliver},
		{"attempts exhausted",
			poseidonv1alpha1.QueuedPrompt{Attempts: maxDeliveryAttempts}, never, decideAbandon},
		{"exhausted but confirmed landed",
			poseidonv1alpha1.QueuedPrompt{State: poseidonv1alpha1.PromptSubmitted, Attempts: maxDeliveryAttempts},
			func() bool { return true }, decideConfirmed},
		{"exhausted and confirmed lost",
			poseidonv1alpha1.QueuedPrompt{State: poseidonv1alpha1.PromptSubmitted, Attempts: maxDeliveryAttempts},
			func() bool { return false }, decideAbandon},
		// The counter is the normal exit; age is what makes the loop terminate
		// even when every increment was lost to a write race.
		{"handed over and older than the cap",
			poseidonv1alpha1.QueuedPrompt{State: poseidonv1alpha1.PromptSubmitted, QueuedAt: queuedAgo(textPromptAge + time.Minute)},
			func() bool { return false }, decideAbandon},
		{"stale but confirmed landed",
			poseidonv1alpha1.QueuedPrompt{State: poseidonv1alpha1.PromptSubmitted, QueuedAt: queuedAgo(textPromptAge + time.Minute)},
			func() bool { return true }, decideConfirmed},
		{"handed over and still inside the cap",
			poseidonv1alpha1.QueuedPrompt{State: poseidonv1alpha1.PromptSubmitted, QueuedAt: queuedAgo(time.Minute)},
			func() bool { return false }, decideDeliver},
		// Age judges only entries the operator actually handed over: one still
		// waiting on a session that never came up has consumed no attempt, and
		// dropping it would lose a message nobody ever tried to deliver.
		{"never handed over, however long it waited",
			poseidonv1alpha1.QueuedPrompt{State: poseidonv1alpha1.PromptPending, QueuedAt: queuedAgo(24 * time.Hour)},
			never, decideDeliver},
		{"legacy entry with no queuedAt",
			poseidonv1alpha1.QueuedPrompt{State: poseidonv1alpha1.PromptSubmitted},
			func() bool { return false }, decideDeliver},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := decidePrompt(tc.prompt, now, tc.landed); got != tc.want {
				t.Errorf("decidePrompt = %q, want %q", got, tc.want)
			}
		})
	}
}

// deliveryFor hands the harness everything it needs about one entry and nothing
// about the queue: the session, the correlation id, Poseidon's own pre-delivery
// work and the recorded model change.
func TestDeliveryFor(t *testing.T) {
	h, _ := harness.For("claude")
	model, effort := "claude-opus-4-7", poseidonv1alpha1.VesselEffort("max")
	vessel := &poseidonv1alpha1.Vessel{Spec: poseidonv1alpha1.VesselSpec{Chat: "own"}}
	vessel.OpenChat("cht_b", "chat-b")
	vessel.SetModel("cht_b", model)
	vessel.SetEffort("cht_b", effort)
	p := poseidonv1alpha1.QueuedPrompt{
		ID:         "3fd0b3ac-9a1e-4c11-8b1a-000000000000",
		SessionKey: "chat-b",
		Images:     []poseidonv1alpha1.QueuedImage{{ID: "att-1", Path: "/home/agent/.poseidon/pastes/att-1.png"}},
	}
	got := deliveryFor(h, vessel, p)

	if got.Session != h.Session("chat-b") {
		t.Errorf("Session = %+v", got.Session)
	}
	if got.ID != p.ID {
		t.Errorf("ID = %q, want the queue entry id", got.ID)
	}
	if !got.HasModel || got.Model != "claude-opus-4-7" {
		t.Errorf("model = (%v, %q)", got.HasModel, got.Model)
	}
	if !got.HasEffort || got.Effort != "max" {
		t.Errorf("effort = (%v, %q)", got.HasEffort, got.Effort)
	}
	if !strings.Contains(got.Setup, "/agent/image/att-1") {
		t.Errorf("Setup must fetch the attachment:\n%s", got.Setup)
	}

	// A chat with no override recorded must be distinguishable from one reset to
	// the launch default.
	plain := deliveryFor(h, vessel, poseidonv1alpha1.QueuedPrompt{})
	if plain.HasModel || plain.HasEffort || plain.Setup != "" {
		t.Errorf("an untouched chat must deliver bare: %+v", plain)
	}

	// A fork or rewind reaches only a harness that can stage it.
	branched := &poseidonv1alpha1.Vessel{Spec: poseidonv1alpha1.VesselSpec{Chat: "own"}}
	branched.OpenChat("cht_f", "chat-f")
	branched.UpdateChat("cht_f", func(c *poseidonv1alpha1.VesselChat) bool {
		c.Fork, c.Rewind = poseidonv1alpha1.Cut("", "a1"), poseidonv1alpha1.Cut("n1", "a2")
		return true
	})
	fake, _ := harness.For(fakeHarness.Name())
	for _, c := range []struct {
		h    harness.Harness
		want harness.Delivery
	}{
		{h, harness.Delivery{ForkFrom: "/data/workspace", ForkAt: "a1", RewindNonce: "n1", RewindAt: "a2"}},
		{fake, harness.Delivery{}},
	} {
		got := deliveryFor(c.h, branched, poseidonv1alpha1.QueuedPrompt{SessionKey: "chat-f"})
		if got.ForkFrom != c.want.ForkFrom || got.ForkAt != c.want.ForkAt ||
			got.RewindNonce != c.want.RewindNonce || got.RewindAt != c.want.RewindAt {
			t.Errorf("%s: fork/rewind = %+v, want %+v", c.h.Name(), got, c.want)
		}
	}

	// The harness withdraws parked state only on the try the cap allows last.
	for attempts := int32(1); attempts <= maxDeliveryAttempts; attempts++ {
		if got := deliveryFor(h, vessel, poseidonv1alpha1.QueuedPrompt{Attempts: attempts}).LastAttempt; got != (attempts == maxDeliveryAttempts) {
			t.Errorf("attempt %d: LastAttempt = %v", attempts, got)
		}
	}
}

// The attachment fetch pulls each image into its in-pod path using the
// vessel-authenticated channel, and is best-effort: a failed download must never
// abort the surrounding set -e script, because losing the text of the prompt
// over a missing image is the worse outcome.
func TestCliFetchImagesScript(t *testing.T) {
	images := []poseidonv1alpha1.QueuedImage{
		{ID: "11111111-1111-1111-1111-111111111111", Path: "/home/agent/.poseidon/pastes/11111111-1111-1111-1111-111111111111.png"},
		{ID: "22222222-2222-2222-2222-222222222222", Path: "/home/agent/.poseidon/pastes/22222222-2222-2222-2222-222222222222.jpg"},
	}
	got := cliFetchImagesScript(images)

	for _, img := range images {
		if !strings.Contains(got, "/agent/image/"+img.ID) {
			t.Errorf("must fetch image %s from the gateway:\n%s", img.ID, got)
		}
		if !strings.Contains(got, "-o '"+img.Path+"'") {
			t.Errorf("must fetch image %s into its in-pod path:\n%s", img.ID, got)
		}
	}
	if !strings.Contains(got, `-H "Authorization: Bearer ${POSEIDON_AUTH_TOKEN}"`) ||
		!strings.Contains(got, `-H "X-Poseidon-Vessel: ${POSEIDON_VESSEL_NAME}"`) {
		t.Errorf("image fetch must use the vessel-authenticated channel:\n%s", got)
	}
	if !strings.Contains(got, "|| echo") {
		t.Errorf("image fetch must be best-effort (|| echo …) so it can't abort set -e:\n%s", got)
	}
	if got := cliFetchImagesScript(nil); got != "" {
		t.Errorf("a text-only prompt must add nothing to the delivery, got %q", got)
	}
	if got := cliFetchImagesScript([]poseidonv1alpha1.QueuedImage{{ID: `$(id)`, Path: "/tmp/x"}, {ID: "../a", Path: "/tmp/y"}}); got != "" {
		t.Errorf("unsafe image ids must be skipped, got %q", got)
	}
	if got := deliveryTimeoutFor(make([]poseidonv1alpha1.QueuedImage, 20)); got != execDeliveryTimeout+maxDeliveryImageAllowance {
		t.Errorf("deliveryTimeoutFor(20) = %v, want %v", got, execDeliveryTimeout+maxDeliveryImageAllowance)
	}
	tb := &tailBuffer{limit: 8}
	_, _ = tb.Write([]byte("012345"))
	_, _ = tb.Write([]byte("6789"))
	if tb.String() != "23456789" {
		t.Errorf("tailBuffer = %q, want 23456789", tb.String())
	}
}

// An interrupt cancels prompts queued ahead of it in its own session only; the
// correction typed right after Stop, behind the marker, still lands.
func TestInterruptCancellations(t *testing.T) {
	q := func(key string, interrupt bool) poseidonv1alpha1.QueuedPrompt {
		return poseidonv1alpha1.QueuedPrompt{SessionKey: key, Interrupt: interrupt}
	}
	tests := []struct {
		name    string
		pending []poseidonv1alpha1.QueuedPrompt
		want    []bool
	}{
		{
			name:    "a prompt behind the marker survives",
			pending: []poseidonv1alpha1.QueuedPrompt{q("", false), q("", true), q("", false), q("chat-2", false)},
			want:    []bool{true, false, false, false},
		},
		{
			name:    "a marker for chat-1 leaves chat-2 alone",
			pending: []poseidonv1alpha1.QueuedPrompt{q("chat-1", false), q("chat-2", false), q("chat-1", true)},
			want:    []bool{true, false, false},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := interruptCancellations(tt.pending); !slices.Equal(got, tt.want) {
				t.Errorf("cancelled = %v, want %v", got, tt.want)
			}
		})
	}
}

// One title pass serves both callers. A per-chat session passes its raw routing
// key; the vessel's own default session passes none, which is what tells the
// gateway to store the title as status.summary instead of on a chat row. Either
// way the prompt's attachment paths ride along as arguments so the pass can read
// the files the prompt text names — the reason titling moved into the agent's own
// pod.
func TestCliChatTitleScript(t *testing.T) {
	if got, want := cliChatTitleScript("chat.1:2", nil), "poseidon-chat-title.sh 'chat.1:2'"; got != want {
		t.Errorf("keyed title script mismatch:\n got: %q\nwant: %q", got, want)
	}
	got := cliChatTitleScript("", []poseidonv1alpha1.QueuedImage{
		{ID: "att-1", Path: "/home/agent/.poseidon/pastes/att-1.png"},
		{ID: "att-2", Path: "/home/agent/.poseidon/pastes/att-2.pdf"},
	})
	want := "poseidon-chat-title.sh '' " +
		"'/home/agent/.poseidon/pastes/att-1.png' '/home/agent/.poseidon/pastes/att-2.pdf'"
	if got != want {
		t.Errorf("vessel title script mismatch:\n got: %q\nwant: %q", got, want)
	}
	// A retitle switches the helper by env, so an older helper no-ops on its marker.
	if got, want := cliRetitleScript("chat-1"), "POSEIDON_TITLE_MODE=retitle poseidon-chat-title.sh 'chat-1'"; got != want {
		t.Errorf("keyed retitle script mismatch:\n got: %q\nwant: %q", got, want)
	}
	if got, want := cliRetitleScript(""), "POSEIDON_TITLE_MODE=retitle poseidon-chat-title.sh ''"; got != want {
		t.Errorf("vessel retitle script mismatch:\n got: %q\nwant: %q", got, want)
	}
}

// The queue is cleared before any pass starts, so a crash mid-drain can't run a
// retitle twice; a reconciler with no exec channel still drains it.
func TestDrainRetitlesClearsQueueFirst(t *testing.T) {
	v := &poseidonv1alpha1.Vessel{
		ObjectMeta: metav1.ObjectMeta{Name: "cli-x", Namespace: "poseidon"},
		Status: poseidonv1alpha1.VesselStatus{PendingRetitles: []poseidonv1alpha1.QueuedRetitle{
			{SessionKey: "chat-a", Digest: "User: fix the cap"},
			{Digest: "User: ship billing"},
		}},
	}
	r, c := schedulingTestReconciler(t, v)
	pod := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "cli-x", Namespace: "poseidon"}}
	if err := r.drainRetitles(context.Background(), v, pod); err != nil {
		t.Fatalf("drainRetitles: %v", err)
	}
	if got := readVessel(t, c, "cli-x").Status.PendingRetitles; len(got) != 0 {
		t.Fatalf("PendingRetitles = %+v, want drained", got)
	}
}

// The operator's own in-pod scripts are embedded bash; a syntax slip would fail
// at exec time. Guard them with `bash -n` when bash is available. The harness's
// scripts are covered by its own package.
func TestOperatorScriptsShellSyntax(t *testing.T) {
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("bash not available")
	}
	images := []poseidonv1alpha1.QueuedImage{{ID: "att-1", Path: "/home/agent/.poseidon/pastes/att-1.png"}}
	scripts := map[string]string{
		"fetch": cliFetchImagesScript(images),
		"title": cliChatTitleScript("", images),
	}
	for name, script := range scripts {
		cmd := exec.Command(bash, "-n")
		cmd.Stdin = strings.NewReader(script)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Errorf("%s script has a bash syntax error: %v\n%s\n--- script ---\n%s", name, err, out, script)
		}
	}
}

// The counter is the mechanism that retires a wedged session; the age backstop
// only catches the counter failing to advance at all. So the backstop must
// always outlast the wall clock the cap itself can spend — including for a
// prompt whose attachments buy each attempt a much longer exec budget, where a
// flat duration would abandon the prompt a couple of attempts in and lose a
// message the operator was still delivering.
func TestMaxDeliveryAgeOutlastsTheAttemptCap(t *testing.T) {
	for _, tc := range []struct {
		name   string
		prompt poseidonv1alpha1.QueuedPrompt
	}{
		{"text only", poseidonv1alpha1.QueuedPrompt{}},
		{"one image", poseidonv1alpha1.QueuedPrompt{Images: []poseidonv1alpha1.QueuedImage{{ID: "a"}}}},
		{"several images", poseidonv1alpha1.QueuedPrompt{Images: []poseidonv1alpha1.QueuedImage{{ID: "a"}, {ID: "b"}, {ID: "c"}}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			capSpend := maxDeliveryAttempts * deliveryTimeoutFor(tc.prompt.Images)
			if got := maxDeliveryAge(tc.prompt); got <= capSpend {
				t.Errorf("maxDeliveryAge = %s, must exceed the %s the cap alone can spend", got, capSpend)
			}
		})
	}
}

// The one non-zero exit that means "delivered": the guard reached its receipt
// write, which only runs once the script has confirmed the prompt entered the
// conversation, and only the write failed. It has to be told apart from every
// other failure by exit code, and it has to survive the fmt.Errorf wrapping
// execInContainerWithTimeout puts around what remotecommand returns — otherwise
// a full PVC makes each retry paste the prompt again and the sender is finally
// told a message the agent is holding was never sent.
func TestReceiptUnwritableRecognisesTheGuardsExit(t *testing.T) {
	wrap := func(code int) error {
		return fmt.Errorf("exec in pod node-x: %w (stderr: %s)",
			clientexec.CodeExitError{Err: fmt.Errorf("command terminated with exit code %d", code), Code: code},
			"poseidon: action confirmed but its receipt could not be written (disk full?)")
	}
	if !receiptUnwritable(wrap(harness.ReceiptUnwritableExit)) {
		t.Error("the guard's receipt-unwritable exit must be recognised through the wrapping")
	}
	// Everything else is a delivery that did not land and MUST stay retryable.
	for _, code := range []int{1, 2, 7, 8, 10} {
		if receiptUnwritable(wrap(code)) {
			t.Errorf("exit %d must not be read as a lost receipt", code)
		}
	}
	for name, err := range map[string]error{
		"nil":     nil,
		"timeout": context.DeadlineExceeded,
		"plain":   errors.New("exec in pod node-x: connection reset"),
	} {
		if receiptUnwritable(err) {
			t.Errorf("%s must not be read as a lost receipt", name)
		}
	}
	typed := &execError{
		msg:    "exec in pod node-x",
		err:    clientexec.CodeExitError{Err: fmt.Errorf("boom"), Code: harness.ReceiptUnwritableExit},
		stderr: "poseidon: action confirmed but its receipt could not be written (disk full?)",
	}
	if !receiptUnwritable(typed) {
		t.Error("the guard's exit must survive the typed execError wrapper")
	}
	if !strings.Contains(typed.Error(), "stderr: poseidon: action confirmed") {
		t.Errorf("Error() must still carry the stderr: %s", typed)
	}
}

// Every failed delivery wraps the same "command terminated with exit code 7",
// so the span's reason has to come from what the in-pod script SAW. Parsing it
// off the typed error is what separates a TUI that was merely busy from a pane
// with no agent behind it — the distinction 600 identical error spans a week
// could not make.
func TestDeliveryFailure(t *testing.T) {
	err := &execError{
		msg: "exec in pod session-7aa0074a",
		err: clientexec.CodeExitError{Err: fmt.Errorf("command terminated with exit code 7"), Code: 7},
		stderr: "poseidon-relay-deliver: queued but no turn observed within 100s; left queued for retry\n" +
			harness.DiagPrefix + " reason=not-observed harness=relay pane=no-agent thread=019a queued=existing depth=3 turns=8 elapsed=101 final=no",
	}
	got := deliveryFailure(err)
	if got.ExitCode != 7 {
		t.Errorf("exit code = %d, want 7", got.ExitCode)
	}
	if got.Reason != "not-observed" {
		t.Errorf("reason = %q, want not-observed", got.Reason)
	}
	if !strings.Contains(got.Detail, "pane=no-agent") {
		t.Errorf("detail = %q, want the whole diagnostic", got.Detail)
	}
	if strings.Contains(got.Detail, harness.DiagPrefix) {
		t.Errorf("detail = %q, want the prefix stripped", got.Detail)
	}

	// No diagnostic still yields the exit code; a plain error yields nothing.
	bare := &execError{
		msg:    "exec in pod node-x",
		err:    clientexec.CodeExitError{Err: fmt.Errorf("command terminated with exit code 7"), Code: 7},
		stderr: "poseidon: delivery not confirmed; leaving prompt queued for retry",
	}
	if got := deliveryFailure(bare); got.ExitCode != 7 || got.Reason != "" || got.Detail != "" {
		t.Errorf("deliveryFailure = %+v, want exit 7 and nothing else", got)
	}
	if got := deliveryFailure(errors.New("connection reset")); got != (obs.DeliveryFailure{}) {
		t.Errorf("deliveryFailure(plain) = %+v, want zero", got)
	}
}

// Which backstop retired the entry is the difference between "the session is
// wedged" and "the attempt counter is not advancing" — two different bugs.
func TestAbandonReasonNamesTheBackstop(t *testing.T) {
	now := time.Now()
	capped := poseidonv1alpha1.QueuedPrompt{Attempts: maxDeliveryAttempts, State: poseidonv1alpha1.PromptSubmitted}
	if got := abandonReason(capped, now); got != "max-attempts" {
		t.Errorf("abandonReason = %q, want max-attempts", got)
	}
	stale := poseidonv1alpha1.QueuedPrompt{
		Attempts: 1,
		State:    poseidonv1alpha1.PromptSubmitted,
		QueuedAt: metav1.NewTime(now.Add(-2 * maxDeliveryAge(poseidonv1alpha1.QueuedPrompt{}))),
	}
	if got := abandonReason(stale, now); got != "max-age" {
		t.Errorf("abandonReason = %q, want max-age", got)
	}
}

// A readiness gate that never opens consumes no attempt, so nothing else marks
// the queue as stuck; the deferral itself has to become visible once the wait
// outlasts any honest cold boot.
func TestDeferredTooLong(t *testing.T) {
	now := time.Now()
	at := func(d time.Duration) metav1.Time { return metav1.NewTime(now.Add(-d)) }
	if stuck, _ := deferredTooLong(nil, now); stuck {
		t.Error("an empty queue is never stuck")
	}
	if stuck, _ := deferredTooLong([]poseidonv1alpha1.QueuedPrompt{{QueuedAt: at(30 * time.Second)}}, now); stuck {
		t.Error("a queue younger than readinessPatience must stay quiet")
	}
	if stuck, _ := deferredTooLong([]poseidonv1alpha1.QueuedPrompt{{}}, now); stuck {
		t.Error("a zero QueuedAt has no age to judge")
	}
	stuck, oldest := deferredTooLong([]poseidonv1alpha1.QueuedPrompt{{QueuedAt: at(time.Minute)}, {QueuedAt: at(5 * time.Minute)}}, now)
	if !stuck || !oldest.Equal(now.Add(-5*time.Minute)) {
		t.Errorf("the oldest entry decides: stuck=%v oldest=%v", stuck, oldest)
	}
}

// A pod whose session failed readiness and never will is failed rather than held awake by its queue, and
// failing it does not reboot it: the boot's own LastActivityTime is no wake signal.
func TestBootFailed(t *testing.T) {
	now := time.Now()
	ago := func(d time.Duration) metav1.Time { return metav1.NewTime(now.Add(-d)) }
	pod := func(started time.Duration, agent corev1.ContainerState) *corev1.Pod {
		return &corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{CreationTimestamp: ago(started)},
			Spec:       corev1.PodSpec{Containers: []corev1.Container{{Name: "agent"}, {Name: "dind"}}},
			Status: corev1.PodStatus{Phase: corev1.PodRunning, ContainerStatuses: []corev1.ContainerStatus{
				{Name: "agent", State: agent},
				{Name: "dind", State: corev1.ContainerState{Running: &corev1.ContainerStateRunning{}}},
			}},
		}
	}
	running := corev1.ContainerState{Running: &corev1.ContainerStateRunning{}}
	exited := corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{ExitCode: 1}}
	queued := func(d time.Duration, attempts int32) []poseidonv1alpha1.QueuedPrompt {
		return []poseidonv1alpha1.QueuedPrompt{{QueuedAt: ago(d), Attempts: attempts}}
	}
	for _, tc := range []struct {
		name  string
		pod   *corev1.Pod
		queue []poseidonv1alpha1.QueuedPrompt
		want  bool
	}{
		{"healthy, nothing queued", pod(time.Hour, running), nil, false},
		{"cold boot, queue not yet delivered", pod(time.Minute, running), queued(7*24*time.Hour, 0), false},
		{"agent exited, nothing queued", pod(10*time.Second, exited), nil, true},
		{"agent exited behind a queue", pod(10*time.Second, exited), queued(time.Minute, 0), true},
		{"session never ready since the pod started", pod(20*time.Minute, running), queued(7*24*time.Hour, 0), true},
		{"fresh prompt into a long-lived pod", pod(48*time.Hour, running), queued(time.Minute, 0), false},
		{"long-lived pod, session gone for a prompt", pod(48*time.Hour, running), queued(20*time.Minute, 0), true},
		{"attempts carried over from an earlier pod", pod(20*time.Minute, running), queued(time.Hour, 3), true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := agentExited(tc.pod) || readinessExpired(tc.pod, tc.queue, now); got != tc.want {
				t.Fatalf("pod failed = %v, want %v", got, tc.want)
			}
			if !tc.want {
				return
			}
			boot, failedAt := tc.pod.CreationTimestamp, metav1.NewTime(now)
			v := &poseidonv1alpha1.Vessel{Status: poseidonv1alpha1.VesselStatus{
				Phase: poseidonv1alpha1.VesselPhaseFailed, LastActivityTime: &boot, CompletionTime: &failedAt,
			}}
			if wakeSignaled(v) {
				t.Fatal("the failed boot's own stamp woke it again")
			}
		})
	}
}

// A mid-pass write races nothing back in: entries the pass already dropped,
// confirmed or abandoned stay gone even when the tail commit loses to a heartbeat.
func TestPublishedQueueLeavesOutWhatThePassAlreadyRemoved(t *testing.T) {
	queue := []poseidonv1alpha1.QueuedPrompt{{ID: "abandoned"}, {ID: "kept"}, {ID: "confirmed"}, {ID: "current"}, {ID: "later"}}
	kept := make([]poseidonv1alpha1.QueuedPrompt, 1, 8)
	kept[0] = queue[1]
	got := publishedQueue(kept, queue, 3)
	var ids []string
	for _, p := range got {
		ids = append(ids, p.ID)
	}
	if want := []string{"kept", "current", "later"}; !slices.Equal(ids, want) {
		t.Errorf("published = %v, want %v", ids, want)
	}
	kept = append(kept, poseidonv1alpha1.QueuedPrompt{ID: "appended"})
	if got[1].ID != "current" || kept[1].ID != "appended" {
		t.Errorf("appending to kept after publishing overwrote the published queue: %v", got[1].ID)
	}
}

func TestKickVesselTitle(t *testing.T) {
	newVessel := func(summary, prompt string) *poseidonv1alpha1.Vessel {
		v := &poseidonv1alpha1.Vessel{
			ObjectMeta: metav1.ObjectMeta{Name: "ves-title", Namespace: "poseidon"},
			Spec:       poseidonv1alpha1.VesselSpec{Prompt: prompt},
		}
		v.Status.Summary = summary
		return v
	}
	newPod := func(uid types.UID) *corev1.Pod {
		return &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "ves-title", Namespace: "poseidon", UID: uid}}
	}

	waitIdle := func(t *testing.T, r *VesselReconciler, key types.NamespacedName) {
		t.Helper()
		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) {
			r.titleMu.Lock()
			inFlight := r.vesselTitles[key].inFlight
			r.titleMu.Unlock()
			if !inFlight {
				return
			}
			time.Sleep(time.Millisecond)
		}
		t.Fatal("timed out waiting for title pass to finish")
	}

	t.Run("deduplicates while in-flight", func(t *testing.T) {
		started := make(chan struct{}, 2)
		release := make(chan struct{})
		var calls atomic.Int32
		r := &VesselReconciler{
			titleExec: func(ctx context.Context, _, _, _ string, _ *strings.Reader, _ time.Duration) error {
				calls.Add(1)
				started <- struct{}{}
				<-release
				return nil
			},
		}
		v, pod := newVessel("", "hello"), newPod("uid-1")
		key := types.NamespacedName{Namespace: v.Namespace, Name: v.Name}
		r.kickVesselTitle(pod, v)
		<-started
		r.kickVesselTitle(pod, v)
		close(release)
		waitIdle(t, r, key)
		if got := calls.Load(); got != 1 {
			t.Fatalf("calls = %d, want 1", got)
		}
	})

	t.Run("spaces retries by cooldown and caps at 3 even on exit 0 with empty summary", func(t *testing.T) {
		var nowMu sync.Mutex
		now := time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC)
		advance := func(d time.Duration) {
			nowMu.Lock()
			now = now.Add(d)
			nowMu.Unlock()
		}
		var calls atomic.Int32
		r := &VesselReconciler{
			titleNow: func() time.Time {
				nowMu.Lock()
				defer nowMu.Unlock()
				return now
			},
			titleExec: func(ctx context.Context, _, _, _ string, _ *strings.Reader, _ time.Duration) error {
				calls.Add(1)
				return nil
			},
		}
		v, pod := newVessel("", "hello"), newPod("uid-1")
		key := types.NamespacedName{Namespace: v.Namespace, Name: v.Name}

		// Attempt 1 runs immediately; immediate retry inside cooldown is skipped.
		r.kickVesselTitle(pod, v)
		waitIdle(t, r, key)
		r.kickVesselTitle(pod, v)
		if got := calls.Load(); got != 1 {
			t.Fatalf("within cooldown calls = %d, want 1", got)
		}

		// Attempts 2 and 3 run once cooldown elapses; attempt 4 is capped.
		for want := int32(2); want <= maxVesselTitleAttempts; want++ {
			advance(vesselTitleRetryCooldown)
			r.kickVesselTitle(pod, v)
			waitIdle(t, r, key)
			if got := calls.Load(); got != want {
				t.Fatalf("attempt %d calls = %d", want, got)
			}
		}
		advance(vesselTitleRetryCooldown)
		r.kickVesselTitle(pod, v)
		if got := calls.Load(); got != maxVesselTitleAttempts {
			t.Fatalf("after cap calls = %d, want %d", got, maxVesselTitleAttempts)
		}

		// A recreated pod gets a new UID and a fresh budget.
		r.kickVesselTitle(newPod("uid-2"), v)
		waitIdle(t, r, key)
		if got := calls.Load(); got != maxVesselTitleAttempts+1 {
			t.Fatalf("after pod UID change calls = %d, want %d", got, maxVesselTitleAttempts+1)
		}
	})

	t.Run("skips once summary is set and never wedges on empty prompt", func(t *testing.T) {
		var calls atomic.Int32
		r := &VesselReconciler{
			titleExec: func(ctx context.Context, _, _, _ string, _ *strings.Reader, _ time.Duration) error {
				calls.Add(1)
				return nil
			},
		}
		pod := newPod("uid-1")
		v := newVessel("", "hello")
		key := types.NamespacedName{Namespace: v.Namespace, Name: v.Name}
		r.kickVesselTitle(pod, newVessel("", "   "))
		r.kickVesselTitle(pod, newVessel("Already titled", "hello"))
		if got := calls.Load(); got != 0 {
			t.Fatalf("calls = %d, want 0", got)
		}
		r.kickVesselTitle(pod, v)
		waitIdle(t, r, key)
		if got := calls.Load(); got != 1 {
			t.Fatalf("calls after real prompt = %d, want 1", got)
		}
	})

	t.Run("forgetVesselTitle while in-flight does not re-insert on completion", func(t *testing.T) {
		started := make(chan struct{})
		release := make(chan struct{})
		r := &VesselReconciler{
			titleExec: func(ctx context.Context, _, _, _ string, _ *strings.Reader, _ time.Duration) error {
				close(started)
				<-release
				return nil
			},
		}
		v, pod := newVessel("", "hello"), newPod("")
		key := types.NamespacedName{Namespace: v.Namespace, Name: v.Name}
		r.kickVesselTitle(pod, v)
		<-started
		r.forgetVesselTitle(key)
		close(release)
		// Run a second vessel through kickVesselTitle to let the first goroutine's defer complete.
		other := newVessel("", "other")
		other.Name = "ves-other"
		otherKey := types.NamespacedName{Namespace: other.Namespace, Name: other.Name}
		r.titleExec = func(ctx context.Context, _, _, _ string, _ *strings.Reader, _ time.Duration) error { return nil }
		r.kickVesselTitle(newPod("uid-other"), other)
		waitIdle(t, r, otherKey)
		r.titleMu.Lock()
		_, exists := r.vesselTitles[key]
		r.titleMu.Unlock()
		if exists {
			t.Fatal("pruned vessel entry was re-inserted on completion")
		}
	})

	t.Run("BaseCtx cancellation cancels in-flight title exec", func(t *testing.T) {
		baseCtx, cancel := context.WithCancel(context.Background())
		started := make(chan struct{})
		ctxDone := make(chan error, 1)
		r := &VesselReconciler{
			BaseCtx: baseCtx,
			titleExec: func(ctx context.Context, _, _, _ string, _ *strings.Reader, _ time.Duration) error {
				close(started)
				<-ctx.Done()
				ctxDone <- ctx.Err()
				return ctx.Err()
			},
		}
		r.kickVesselTitle(newPod("uid-1"), newVessel("", "hello"))
		<-started
		cancel()
		select {
		case err := <-ctxDone:
			if !errors.Is(err, context.Canceled) {
				t.Fatalf("ctx err = %v, want context.Canceled", err)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("in-flight title exec did not observe BaseCtx cancellation")
		}
	})
}

package controller

import (
	"strings"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"
)

// The queue entry is the only copy of what the human typed, so an abandoned
// prompt must come back to them verbatim rather than as a bare "delivery failed".
func TestUndeliveredPromptReason(t *testing.T) {
	got := undeliveredPromptReason("  re-run the failed traces  ")
	if !strings.Contains(got, "re-run the failed traces") || strings.Contains(got, "  re-run") {
		t.Errorf("reason should quote the trimmed prompt back, got %q", got)
	}

	// A byte-wise cut of multi-byte runes would emit invalid UTF-8.
	got = undeliveredPromptReason(strings.Repeat("é", undeliveredEchoRunes+50))
	if !strings.Contains(got, "…") || !strings.ContainsRune(got, 'é') {
		t.Errorf("over-long prompt should be echoed and elided, got %q", got)
	}
	if strings.ContainsRune(got, '\uFFFD') {
		t.Fatalf("truncation split a rune: %q", got)
	}

	if got := undeliveredPromptReason("   "); !strings.Contains(got, "send it again") {
		t.Errorf("empty prompt should still yield actionable text, got %q", got)
	}
}

// The wait lands on the chat whose pane lost the prompt, leaving its siblings untouched, and keeps
// the vessel warm: sleeping now would strand a message the human still has to re-send.
func TestFailDelivery(t *testing.T) {
	for _, tc := range []struct {
		name, pane, want string
	}{
		{name: "base pane", pane: "", want: "own"},
		{name: "a chat's pane", pane: "chat-a", want: "cht_a"},
		{name: "a pane no chat runs in", pane: "chat-x"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			v := &poseidonv1alpha1.Vessel{Spec: poseidonv1alpha1.VesselSpec{Chat: "own"}}
			v.OpenChat("cht_a", "chat-a")
			v.OpenChat("cht_b", "chat-b")
			v.SetActivity("cht_b", poseidonv1alpha1.VesselActivityIdle, metav1.Now())

			failDelivery(v, poseidonv1alpha1.QueuedPrompt{SessionKey: tc.pane, Prompt: "lost message", Attempts: 8})

			for _, id := range []string{"own", "cht_a", "cht_b"} {
				c, _ := v.Chat(id)
				waiting := c.Activity == poseidonv1alpha1.VesselActivityWaiting &&
					c.WaitingKind == poseidonv1alpha1.WaitKindDeliveryFailed && strings.Contains(c.WaitingReason, "lost message") &&
					c.Undelivered != nil && c.Undelivered.Prompt == "lost message" && c.Undelivered.Attempts == 0
				if waiting != (id == tc.want) {
					t.Errorf("chat %s = %+v, want waiting only on %q", id, c, tc.want)
				}
			}
			if (v.Status.LastActivityTime != nil) != (tc.want != "") {
				t.Errorf("LastActivityTime = %v", v.Status.LastActivityTime)
			}
		})
	}
}

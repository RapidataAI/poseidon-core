package splits

import (
	"context"
	"strings"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"
	"github.com/RapidataAI/poseidon-core/pkg/chatsession"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi/moduletest"
)

// Two auto-approved children slept with only their seed prompt and the parent never heard:
// a child at rest whose opening prompt never finished a turn tells its parent exactly once.
func TestStallNotice(t *testing.T) {
	ended := metav1.Now()
	for _, tc := range []struct {
		name  string
		phase poseidonv1alpha1.VesselPhase
		set   func(v *poseidonv1alpha1.Vessel)
		state string
		told  bool
		says  string
	}{
		{name: "asleep with no turn", phase: poseidonv1alpha1.VesselPhaseSleeping, told: true},
		{name: "failed with no turn", phase: poseidonv1alpha1.VesselPhaseFailed, told: true,
			set:  func(v *poseidonv1alpha1.Vessel) { v.Status.FailureReason = "Evicted: memory" },
			says: "failed (Evicted: memory)"},
		{name: "a finished turn", phase: poseidonv1alpha1.VesselPhaseSleeping,
			set: func(v *poseidonv1alpha1.Vessel) {
				v.SetTurnEnd(v.Spec.Chat, poseidonv1alpha1.VesselTurnCompleted, "", ended)
			}},
		{name: "a resume prompt queued", phase: poseidonv1alpha1.VesselPhaseSleeping,
			set: func(v *poseidonv1alpha1.Vessel) {
				v.Status.PendingPrompts = []poseidonv1alpha1.QueuedPrompt{{ID: "r", Prompt: chatsession.ResumePrompt}}
			}},
		{name: "still running", phase: poseidonv1alpha1.VesselPhaseRunning},
		{name: "work already done", phase: poseidonv1alpha1.VesselPhaseSleeping, state: "done"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			s := newSplitsTest(t, "conductor", "a")
			s.track("conductor")
			s.place("conductor", "a")
			if tc.state != "" {
				moduletest.SetWorkState(t, s.pool, s.name("a"), tc.state)
			}
			k8s := s.host.Cluster().Client()
			var v poseidonv1alpha1.Vessel
			if err := k8s.Get(ctx, client.ObjectKey{Namespace: "poseidon", Name: s.name("a")}, &v); err != nil {
				t.Fatal(err)
			}
			v.Spec.Prompt = "fix the issue"
			v.Status.Phase = tc.phase
			if tc.set != nil {
				tc.set(&v)
			}
			if err := k8s.Update(ctx, &v); err != nil {
				t.Fatal(err)
			}

			s.host.StopVessel(ctx, s.name("a"))
			s.host.StopVessel(ctx, s.name("a"))

			inj := s.host.Injected()
			told := len(inj) == 1 && inj[0].To.Vessel == s.name("conductor") && isStalledEcho(inj[0].Prompt)
			if told != tc.told || (!tc.told && len(inj) != 0) {
				t.Fatalf("injected %+v, want told=%v once", inj, tc.told)
			}
			if told && !strings.Contains(inj[0].Prompt, tc.says) {
				t.Fatalf("prompt %q, want it to say %q", inj[0].Prompt, tc.says)
			}
		})
	}
}

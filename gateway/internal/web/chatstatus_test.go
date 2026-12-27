package web

import (
	"context"
	"slices"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"
	"github.com/RapidataAI/poseidon-core/gateway/internal/chathub"
)

// busyVessel is a Running cli vessel whose own chat is in activity.
func busyVessel(name string, activity poseidonv1alpha1.VesselActivity) *poseidonv1alpha1.Vessel {
	v := cliVessel(name, poseidonv1alpha1.VesselPhaseRunning)
	v.SetActivity(ownChat, activity, metav1.Now())
	return v
}

// drain reports the phases a subscriber received without blocking.
func drain(ch <-chan chathub.Event) []string {
	var got []string
	for {
		select {
		case ev := <-ch:
			got = append(got, ev.Phase)
		default:
			return got
		}
	}
}

func unschedulableVessel(name string) *poseidonv1alpha1.Vessel {
	v := busyVessel(name, poseidonv1alpha1.VesselActivityIdle)
	v.Status.PendingPrompts = []poseidonv1alpha1.QueuedPrompt{{ID: "p1", QueuedAt: metav1.Now()}}
	v.Status.SchedulingIssue = &poseidonv1alpha1.VesselSchedulingIssue{
		Reason: poseidonv1alpha1.SchedulingReasonVolumeZone,
		Since:  metav1.Now(),
	}
	return v
}

// A finished turn gets the idle frame its pod never sent (an OOMKilled agent's line would stay
// pinned); a live turn, a cold start or the agent's own line stays, and a booting line names a stuck pod.
func TestReconcileStickyStatus(t *testing.T) {
	queued := busyVessel("session-1", poseidonv1alpha1.VesselActivityIdle)
	queued.Status.PendingPrompts = []poseidonv1alpha1.QueuedPrompt{{ID: "p1", QueuedAt: metav1.Now()}}
	sibling := busyVessel("session-1", poseidonv1alpha1.VesselActivityIdle)
	sibling.OpenChat("cht_mine", "chat-mine")
	sibling.OpenChat("cht_sibling", "chat-sibling")
	sibling.SetActivity("cht_sibling", poseidonv1alpha1.VesselActivityBusy, metav1.Now())
	placed := unschedulableVessel("session-1")
	placed.Status.SchedulingIssue = nil
	stuckLabel := bootingLabel(&poseidonv1alpha1.VesselSchedulingIssue{Reason: poseidonv1alpha1.SchedulingReasonVolumeZone})
	tool := chathub.StatusEvent(chathub.PhaseTool, "Reading files")
	for _, tc := range []struct {
		name       string
		v          *poseidonv1alpha1.Vessel
		sessionKey string
		sticky     *chathub.Event
		kept       bool
		phase      string
		label      string
		published  []string
	}{
		{name: "finished turn ends", v: busyVessel("session-1", poseidonv1alpha1.VesselActivityIdle), sticky: &tool,
			published: []string{chathub.PhaseTool, chathub.PhaseIdle}},
		{name: "busy turn stays", v: busyVessel("session-1", poseidonv1alpha1.VesselActivityBusy), sticky: &tool, kept: true},
		{name: "waiting turn stays", v: busyVessel("session-1", poseidonv1alpha1.VesselActivityWaiting), sticky: &tool, kept: true},
		{name: "cold start stays", v: queued, sticky: ptr(chathub.StatusEvent(chathub.PhaseBooting, "Starting your session…")), kept: true},
		{name: "no sticky publishes nothing", published: []string{}},
		{name: "reaped vessel ends", sticky: ptr(chathub.StatusEvent(chathub.PhaseThinking, "Thinking…"))},
		{name: "a sibling's turn does not keep it", v: sibling, sessionKey: "chat-mine", sticky: &tool},
		{name: "unschedulable pod explains", v: unschedulableVessel("session-1"),
			sticky: ptr(chathub.StatusEvent(chathub.PhaseBooting, bootingLabelDefault)), kept: true, label: stuckLabel},
		{name: "agent status is newer", v: unschedulableVessel("session-1"),
			sticky: ptr(chathub.StatusEvent(chathub.PhaseThinking, "Thinking…")), kept: true, phase: chathub.PhaseThinking},
		{name: "placed pod restores the label", v: placed,
			sticky: ptr(chathub.StatusEvent(chathub.PhaseBooting, "Waiting for a machine: …")), kept: true, label: bootingLabelDefault},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var vessels []*poseidonv1alpha1.Vessel
			if tc.v != nil {
				vessels = append(vessels, tc.v)
			}
			h := newChatHandler(t, true, vessels...)
			hub := chathub.New()
			h.chatHub = hub
			stream := "session-1"
			if tc.sessionKey != "" {
				stream = tc.sessionKey
			}
			if tc.sticky != nil {
				hub.Publish(stream, *tc.sticky)
			}
			ch, cancel := hub.Subscribe(stream)
			defer cancel()

			h.sessions.reconcileStickyStatus(context.Background(), "session-1", tc.sessionKey, stream)

			got, ok := hub.Status(stream)
			if ok != tc.kept {
				t.Fatalf("sticky kept = %v, want %v (%+v)", ok, tc.kept, got)
			}
			if (tc.phase != "" && got.Phase != tc.phase) || (tc.label != "" && got.Label != tc.label) {
				t.Fatalf("status = %+v, want phase %q label %q", got, tc.phase, tc.label)
			}
			if phases := drain(ch); tc.published != nil && !slices.Equal(phases, tc.published) {
				t.Fatalf("phases = %v, want %v", phases, tc.published)
			}
		})
	}
}

func ptr[T any](v T) *T { return &v }

// A replica that never published the booting line (it restarted) still shows
// the reason to a viewer who opens the chat.
func TestSeedSchedulingStatusWithoutSticky(t *testing.T) {
	h := newChatHandler(t, true, unschedulableVessel("session-1"))
	hub := chathub.New()
	h.chatHub = hub

	h.sessions.seedSchedulingStatus(context.Background(), "session-1", "", "session-1")

	if got, ok := hub.Status("session-1"); !ok || got.Phase != chathub.PhaseBooting {
		t.Fatalf("status = %+v ok=%v, want a booting line", got, ok)
	}
}

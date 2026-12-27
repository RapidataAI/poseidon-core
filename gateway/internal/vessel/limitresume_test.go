package vessel

import (
	"context"
	"errors"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"
	"github.com/RapidataAI/poseidon-core/pkg/vesselspec"
)

// A due resume queues one prompt into its chat in the write that clears it; a resume not yet due waits,
// a paused owner leaves it due, and a failed, profiled or reassigned vessel drops it without a prompt.
func TestQueueLimitResumes(t *testing.T) {
	now := time.Now()
	due, later := metav1.NewTime(now.Add(-time.Minute)), metav1.NewTime(now.Add(time.Hour))
	for _, tc := range []struct {
		name       string
		at         *metav1.Time
		edit       func(v *poseidonv1alpha1.Vessel)
		paused     bool
		wantPrompt bool
		wantKept   bool
	}{
		{"due", &due, nil, false, true, false},
		{"not yet due", &later, nil, false, false, true},
		{"a paused owner", &due, nil, true, false, true},
		{"a failed vessel", &due, func(v *poseidonv1alpha1.Vessel) { v.Status.Phase = poseidonv1alpha1.VesselPhaseFailed }, false, false, false},
		{"a profiled vessel", &due, func(v *poseidonv1alpha1.Vessel) { v.Spec.Profile = "triage" }, false, false, false},
		{"a reassigned vessel", &due, func(v *poseidonv1alpha1.Vessel) {
			v.Annotations = map[string]string{vesselspec.NeedsOwnerCredentialAnnotation: "true"}
		}, false, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			v := sleepingVessel("cli-x")
			v.Status.Chats["cht_a"] = poseidonv1alpha1.VesselChat{Session: "chat-a", Limit: "rate_limit", LimitResumeAt: tc.at}
			if tc.edit != nil {
				tc.edit(v)
			}
			r := newTreeRouter(t, v)
			if tc.paused {
				r.Paused = func(context.Context, string) error { return errors.New("paused") }
			}
			r.QueueLimitResumes(context.Background(), "cli-x", now)

			var got poseidonv1alpha1.Vessel
			if err := r.K8s.Get(context.Background(), client.ObjectKey{Namespace: "poseidon", Name: "cli-x"}, &got); err != nil {
				t.Fatal(err)
			}
			c := got.Status.Chats["cht_a"]
			queued := len(got.Status.PendingPrompts) == 1 && got.Status.PendingPrompts[0].SessionKey == "chat-a" &&
				got.Status.PendingPrompts[0].Prompt == LimitResumePrompt
			if queued != tc.wantPrompt || len(got.Status.PendingPrompts) > 1 || (c.LimitResumeAt != nil) != tc.wantKept {
				t.Fatalf("prompts %+v, limitResumeAt %v; want prompt %v, kept %v", got.Status.PendingPrompts, c.LimitResumeAt,
					tc.wantPrompt, tc.wantKept)
			}
			if tc.wantPrompt && c.LimitResumedAt == nil {
				t.Fatal("a continued chat records no limitResumedAt")
			}
		})
	}
}

// A message queued for a chat cancels its scheduled limit resume; a stop does not.
func TestEnqueueCancelsTheLimitResume(t *testing.T) {
	at := metav1.NewTime(time.Now().Add(time.Hour))
	for _, tc := range []struct {
		name string
		send func(r *Router) error
		kept bool
	}{
		{"a message", func(r *Router) error {
			return r.EnqueueChatPrompt(context.Background(), "cli-x", "cht_a", "go on", "web", nil)
		}, false},
		{"a stop", func(r *Router) error { return r.InterruptChat(context.Background(), "cli-x", "cht_a") }, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			v := sleepingVessel("cli-x")
			v.Status.Chats["cht_a"] = poseidonv1alpha1.VesselChat{Session: "chat-a", Limit: "rate_limit", LimitResumeAt: &at}
			r := newTreeRouter(t, v)
			if err := tc.send(r); err != nil {
				t.Fatal(err)
			}
			var got poseidonv1alpha1.Vessel
			if err := r.K8s.Get(context.Background(), client.ObjectKey{Namespace: "poseidon", Name: "cli-x"}, &got); err != nil {
				t.Fatal(err)
			}
			if kept := got.Status.Chats["cht_a"].LimitResumeAt != nil; kept != tc.kept {
				t.Fatalf("limit resume kept = %v, want %v", kept, tc.kept)
			}
		})
	}
}

package controller

import (
	"context"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"
	"github.com/RapidataAI/poseidon-core/pkg/chatsession"
	"github.com/RapidataAI/poseidon-core/pkg/k8stest"
	"github.com/RapidataAI/poseidon-core/pkg/obs"
)

// A pod lost before its opening prompt finished a turn left two spawned children asleep with their
// brief unworked and nobody told: the operator must wake them with a resume prompt instead.
func TestSleepLostPod(t *testing.T) {
	ended := metav1.NewTime(time.Now().Add(-time.Minute))
	for _, tc := range []struct {
		name      string
		mutate    func(v *poseidonv1alpha1.Vessel)
		wantQueue []string // panes holding a resume prompt
		wantEvict string
	}{
		{name: "opening prompt never finished a turn", wantQueue: []string{""}, wantEvict: evictBlocked},
		{name: "mid-turn after the first turn",
			mutate: func(v *poseidonv1alpha1.Vessel) {
				v.Status.Chats = map[string]poseidonv1alpha1.VesselChat{
					"own": {LastTurnEndedAt: &ended, Activity: poseidonv1alpha1.VesselActivityBusy}}
			}, wantQueue: []string{""}, wantEvict: evictBlocked},
		{name: "an extra chat mid-turn",
			mutate: func(v *poseidonv1alpha1.Vessel) {
				v.Status.Chats = map[string]poseidonv1alpha1.VesselChat{
					"own":   {LastTurnEndedAt: &ended},
					"cht_x": {Session: "cht_x", Activity: poseidonv1alpha1.VesselActivityBusy}}
			}, wantQueue: []string{"cht_x"}, wantEvict: evictBlocked},
		{name: "idle after a finished turn just sleeps",
			mutate: func(v *poseidonv1alpha1.Vessel) {
				v.Status.Chats = map[string]poseidonv1alpha1.VesselChat{"own": {LastTurnEndedAt: &ended}}
			},
			wantEvict: evictAllowed},
		{name: "a second loss before the wake queues no second prompt",
			mutate: func(v *poseidonv1alpha1.Vessel) {
				v.Status.PendingPrompts = []poseidonv1alpha1.QueuedPrompt{{ID: "r1",
					Prompt: chatsession.ResumePrompt, Source: chatsession.PromptSourceResume}}
			}, wantQueue: []string{""}, wantEvict: evictBlocked},
		{name: "an exhausted budget just sleeps",
			mutate: func(v *poseidonv1alpha1.Vessel) {
				v.Annotations = vesselWithResumeAnnotations(maxEvictResumes, time.Now()).Annotations
			}, wantEvict: evictBlocked},
	} {
		t.Run(tc.name, func(t *testing.T) {
			scheme := k8stest.NewScheme()
			v := &poseidonv1alpha1.Vessel{
				ObjectMeta: metav1.ObjectMeta{Name: "ves-child", Namespace: "poseidon", UID: types.UID("u")},
				Spec:       poseidonv1alpha1.VesselSpec{Harness: "claude", Chat: "own", Prompt: "fix the issue"},
			}
			v.Status.Phase = poseidonv1alpha1.VesselPhaseRunning
			if tc.mutate != nil {
				tc.mutate(v)
			}
			if got := safeToEvictFor(v); got != tc.wantEvict {
				t.Errorf("safeToEvictFor = %q, want %q", got, tc.wantEvict)
			}
			fc := fake.NewClientBuilder().WithScheme(scheme).WithObjects(v).WithStatusSubresource(v).Build()
			r := &VesselReconciler{Client: fc, Scheme: scheme}
			if _, err := r.sleepLostPod(context.Background(), v, obs.ReasonPodSucceeded, nil); err != nil {
				t.Fatalf("sleepLostPod: %v", err)
			}

			var got poseidonv1alpha1.Vessel
			if err := fc.Get(context.Background(), client.ObjectKeyFromObject(v), &got); err != nil {
				t.Fatal(err)
			}
			if got.Status.Phase != poseidonv1alpha1.VesselPhaseSleeping || got.Status.AnyBusy() {
				t.Fatalf("phase %q busy %v, want Sleeping and idle", got.Status.Phase, got.Status.AnyBusy())
			}
			var queued []string
			for _, p := range got.Status.PendingPrompts {
				if p.Source == chatsession.PromptSourceResume && p.ID != "" {
					queued = append(queued, p.SessionKey)
				}
			}
			if len(queued) != len(tc.wantQueue) || (len(queued) > 0 && queued[0] != tc.wantQueue[0]) {
				t.Fatalf("resume prompts for sessions %q, want %q", queued, tc.wantQueue)
			}
			if len(queued) > 0 && !pendingDeliveryWake(&got) {
				t.Fatal("a queued resume prompt must wake the vessel")
			}
		})
	}
}

// A pod killed for memory mid-turn left the turn dead until a person noticed; it must resume with the
// prompt its cause supports, but not loop past the budget, and not when nothing was cut off.
func TestFailCliPodLostToMemory(t *testing.T) {
	ended := metav1.NewTime(time.Now().Add(-time.Minute))
	evicted := func(resource string) corev1.PodStatus {
		return corev1.PodStatus{Phase: corev1.PodFailed, Reason: "Evicted",
			Message: "The node was low on resource: " + resource + ". Threshold quantity: 100Mi, available: 61092Ki."}
	}
	oom := corev1.PodStatus{Phase: corev1.PodRunning, ContainerStatuses: []corev1.ContainerStatus{{Name: "agent",
		State: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{Reason: "OOMKilled", ExitCode: 137, FinishedAt: ended}}}}}
	for _, tc := range []struct {
		name       string
		pod        corev1.PodStatus
		idle       bool
		spent      bool
		wantPrompt string
		wantReason string // set when no resume is wanted
	}{
		{name: "evicted mid-turn", pod: evicted("memory"), wantPrompt: chatsession.ResumePromptNodeMemory},
		{name: "OOM-killed mid-turn", pod: oom, wantPrompt: chatsession.ResumePromptMemory},
		{name: "evicted with the budget spent", pod: evicted("memory"), spent: true, wantReason: "Evicted: memory"},
		{name: "OOM-killed while idle", pod: oom, idle: true, wantReason: "OOMKilled (exit 137)"},
		{name: "evicted for disk", pod: evicted("ephemeral-storage"), wantReason: "Evicted: ephemeral-storage"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			v := &poseidonv1alpha1.Vessel{
				ObjectMeta: metav1.ObjectMeta{Name: "ves-mem", Namespace: "poseidon", UID: types.UID("u")},
				Spec:       poseidonv1alpha1.VesselSpec{Harness: "claude", Chat: "own", Prompt: "crunch the data"},
			}
			v.Status.Phase = poseidonv1alpha1.VesselPhaseRunning
			if tc.idle {
				v.Status.Chats = map[string]poseidonv1alpha1.VesselChat{"own": {LastTurnEndedAt: &ended}}
			}
			if tc.spent {
				v.Annotations = vesselWithResumeAnnotations(maxEvictResumes, time.Now()).Annotations
			}
			pod := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "ves-mem", Namespace: "poseidon"},
				Spec: corev1.PodSpec{Containers: []corev1.Container{{Name: "agent"}}}, Status: tc.pod}
			scheme := k8stest.NewScheme()
			fc := fake.NewClientBuilder().WithScheme(scheme).WithObjects(v, pod).WithStatusSubresource(v).Build()
			r := &VesselReconciler{Client: fc, Scheme: scheme}
			if _, err := r.failCliPod(context.Background(), v, pod, ""); err != nil {
				t.Fatalf("failCliPod: %v", err)
			}
			var got poseidonv1alpha1.Vessel
			if err := fc.Get(context.Background(), client.ObjectKeyFromObject(v), &got); err != nil {
				t.Fatal(err)
			}
			if tc.wantReason != "" {
				if got.Status.Phase != poseidonv1alpha1.VesselPhaseFailed || got.Status.FailureReason != tc.wantReason || len(got.Status.PendingPrompts) != 0 {
					t.Fatalf("got %s %q with %d prompts, want Failed %q and none",
						got.Status.Phase, got.Status.FailureReason, len(got.Status.PendingPrompts), tc.wantReason)
				}
				return
			}
			if len(got.Status.PendingPrompts) != 1 || got.Status.PendingPrompts[0].Prompt != tc.wantPrompt || !pendingDeliveryWake(&got) {
				t.Fatalf("got %s with prompts %+v, want one memory resume prompt that wakes it", got.Status.Phase, got.Status.PendingPrompts)
			}
		})
	}
}

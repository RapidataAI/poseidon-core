package controller

import (
	"context"
	"encoding/json"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"
	"github.com/RapidataAI/poseidon-core/pkg/k8stest"
	"github.com/RapidataAI/poseidon-core/pkg/obs"
)

// patchBodyFor returns the merge-patch bytes patchStatus would send for mutate.
func patchBodyFor(t *testing.T, vessel *poseidonv1alpha1.Vessel, mutate func()) map[string]any {
	t.Helper()
	before := vessel.DeepCopy()
	mutate()
	raw, err := client.MergeFrom(before).Data(vessel)
	if err != nil {
		t.Fatalf("building merge patch: %v", err)
	}
	var out map[string]any
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("unmarshalling patch %s: %v", raw, err)
	}
	return out
}

// The merge-patch semantics patchStatus relies on: lists are replaced wholesale
// (the prompt queue keeps Status().Update) and each patch diffs against a fresh snapshot.
func TestStatusMergePatch(t *testing.T) {
	t.Run("only changed fields, no precondition", func(t *testing.T) {
		vessel := &poseidonv1alpha1.Vessel{}
		vessel.Status.Phase = poseidonv1alpha1.VesselPhaseRunning
		vessel.Status.Summary = "existing summary"
		vessel.Status.URL = "https://old.example/"
		body := patchBodyFor(t, vessel, func() { vessel.Status.URL = "https://new.example/" })
		status, _ := body["status"].(map[string]any)
		if status["url"] != "https://new.example/" || status["summary"] != nil || status["phase"] != nil {
			t.Errorf("status patch = %v, want only the new url", status)
		}
		if _, present := body["metadata"]; present {
			t.Errorf("merge patch should carry no metadata/resourceVersion precondition: %v", body)
		}
	})

	t.Run("chat state merges per chat", func(t *testing.T) {
		now := metav1.Now()
		vessel := &poseidonv1alpha1.Vessel{Spec: poseidonv1alpha1.VesselSpec{Chat: "own"}}
		vessel.OpenChat("cht_a", "chat-a")
		vessel.SetActivity("cht_a", poseidonv1alpha1.VesselActivityBusy, now)
		vessel.SetActivity("own", poseidonv1alpha1.VesselActivityBusy, now)
		body := patchBodyFor(t, vessel, func() {
			vessel.SetActivity("cht_a", poseidonv1alpha1.VesselActivityIdle, now)
		})
		chats, _ := body["status"].(map[string]any)["chats"].(map[string]any)
		if _, ok := chats["cht_a"]; !ok || chats["own"] != nil {
			t.Errorf("chats patch = %v, want cht_a only", chats)
		}
	})

	t.Run("lists are replaced wholesale", func(t *testing.T) {
		vessel := &poseidonv1alpha1.Vessel{}
		vessel.Status.PendingPrompts = []poseidonv1alpha1.QueuedPrompt{{ID: "a"}, {ID: "b"}}
		body := patchBodyFor(t, vessel, func() { vessel.Status.PendingPrompts = vessel.Status.PendingPrompts[:1] })
		if list, _ := body["status"].(map[string]any)["pendingPrompts"].([]any); len(list) != 1 {
			t.Fatalf("pendingPrompts patch = %v, want the whole one-entry list", list)
		}
	})

	t.Run("updatePhase after intermediate status write never emits pendingPrompts or clobbers concurrent appends", func(t *testing.T) {
		ctx := context.Background()
		scheme := k8stest.NewScheme()
		vessel := &poseidonv1alpha1.Vessel{
			ObjectMeta: metav1.ObjectMeta{Name: "ves-race", Namespace: "poseidon", UID: types.UID("u")},
		}
		vessel.Status.Phase = poseidonv1alpha1.VesselPhaseRunning
		vessel.Status.PendingPrompts = []poseidonv1alpha1.QueuedPrompt{{ID: "p1", Prompt: "first"}}
		vessel.Status.PendingRetitles = []poseidonv1alpha1.QueuedRetitle{{Digest: "d"}}

		var sentPatch []byte
		fc := fake.NewClientBuilder().WithScheme(scheme).WithObjects(vessel).WithStatusSubresource(vessel).
			WithInterceptorFuncs(interceptor.Funcs{
				SubResourcePatch: func(ctx context.Context, c client.Client, subResourceName string, obj client.Object, patch client.Patch, opts ...client.SubResourcePatchOption) error {
					var err error
					if sentPatch, err = patch.Data(obj); err != nil {
						return err
					}
					return c.Status().Patch(ctx, obj, patch, opts...)
				},
			}).Build()
		r := &VesselReconciler{Client: fc, Scheme: scheme}

		// Simulate an intermediate Status().Update (like drainRetitles / sweepStaleBusyActivity)
		// followed by the gateway concurrently appending to both queues before updatePhase runs.
		vessel.Status.PendingRetitles = nil
		if err := fc.Status().Update(ctx, vessel); err != nil {
			t.Fatalf("intermediate status update: %v", err)
		}
		var serverCopy poseidonv1alpha1.Vessel
		if err := fc.Get(ctx, client.ObjectKeyFromObject(vessel), &serverCopy); err != nil {
			t.Fatalf("get server copy: %v", err)
		}
		serverCopy.Status.PendingPrompts = append(serverCopy.Status.PendingPrompts, poseidonv1alpha1.QueuedPrompt{ID: "p2", Prompt: "concurrent"})
		serverCopy.Status.PendingRetitles = append(serverCopy.Status.PendingRetitles, poseidonv1alpha1.QueuedRetitle{SessionKey: "s2", Digest: "d2"})
		if err := fc.Status().Update(ctx, &serverCopy); err != nil {
			t.Fatalf("concurrent gateway append: %v", err)
		}

		if _, err := r.updatePhase(ctx, vessel, poseidonv1alpha1.VesselPhaseSleeping, obs.ReasonIdle); err != nil {
			t.Fatalf("updatePhase: %v", err)
		}
		var patchBody map[string]any
		if err := json.Unmarshal(sentPatch, &patchBody); err != nil {
			t.Fatalf("unmarshal patch %s: %v", sentPatch, err)
		}
		status, _ := patchBody["status"].(map[string]any)
		if _, hasPrompts := status["pendingPrompts"]; hasPrompts {
			t.Fatalf("patch must not carry pendingPrompts, got %s", sentPatch)
		}
		if _, hasRetitles := status["pendingRetitles"]; hasRetitles {
			t.Fatalf("patch must not carry pendingRetitles, got %s", sentPatch)
		}
		var got poseidonv1alpha1.Vessel
		if err := fc.Get(ctx, client.ObjectKeyFromObject(vessel), &got); err != nil {
			t.Fatalf("get final vessel: %v", err)
		}
		if len(got.Status.PendingPrompts) != 2 || got.Status.PendingPrompts[1].ID != "p2" {
			t.Fatalf("concurrent prompt clobbered: got %+v", got.Status.PendingPrompts)
		}
		if len(got.Status.PendingRetitles) != 1 || got.Status.PendingRetitles[0].SessionKey != "s2" {
			t.Fatalf("concurrent retitle clobbered: got %+v", got.Status.PendingRetitles)
		}
		if got.Status.Phase != poseidonv1alpha1.VesselPhaseSleeping {
			t.Fatalf("phase = %q, want Sleeping", got.Status.Phase)
		}
	})
}

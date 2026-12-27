package agent

import (
	"context"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"
	"github.com/RapidataAI/poseidon-core/gateway/internal/vessel"
	"github.com/RapidataAI/poseidon-core/pkg/k8stest"
)

// TestDeliverToVessel_CliEnqueuesWithoutRunningPod locks in two review-delivery
// invariants: the prompt keeps its fork session key, and a sleeping cli vessel is
// woken without waiting for a pod to exist.
func TestDeliverToVessel_CliEnqueuesWithoutRunningPod(t *testing.T) {
	v := &poseidonv1alpha1.Vessel{
		ObjectMeta: metav1.ObjectMeta{Name: "cli-review", Namespace: "poseidon"},
		Spec:       poseidonv1alpha1.VesselSpec{},
		Status:     poseidonv1alpha1.VesselStatus{Phase: poseidonv1alpha1.VesselPhaseSleeping}, // no PodName
	}
	c := k8stest.NewBuilder().
		WithStatusSubresource(&poseidonv1alpha1.Vessel{}).
		WithObjects(v).Build()

	svc := &Service{
		Router: &vessel.Router{K8s: c, Namespace: "poseidon"},
	}

	if err := svc.DeliverToVessel(context.Background(), "cli-review", "chat-fork", "a review was posted"); err != nil {
		t.Fatalf("DeliverToVessel: %v", err)
	}

	var got poseidonv1alpha1.Vessel
	if err := c.Get(context.Background(), client.ObjectKey{Namespace: "poseidon", Name: "cli-review"}, &got); err != nil {
		t.Fatalf("get: %v", err)
	}
	if len(got.Status.PendingPrompts) != 1 || got.Status.PendingPrompts[0].Prompt != "a review was posted" {
		t.Fatalf("PendingPrompts = %+v, want one review prompt", got.Status.PendingPrompts)
	}
	if got.Status.PendingPrompts[0].SessionKey != "chat-fork" {
		t.Fatalf("pane = %q, want chat-fork", got.Status.PendingPrompts[0].SessionKey)
	}
	if got.Status.PendingPrompts[0].Source != "review" {
		t.Fatalf("source = %q, want review", got.Status.PendingPrompts[0].Source)
	}
	if got.Status.LastActivityTime == nil {
		t.Fatal("LastActivityTime not stamped — sleeping pod won't wake to receive the review")
	}
}

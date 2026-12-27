package vessel

import (
	"context"
	"errors"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"
	"github.com/RapidataAI/poseidon-core/gateway/internal/agents/agentstest"
	"github.com/RapidataAI/poseidon-core/pkg/vesselspec"
)

// RequestRestart puts a Running vessel to sleep with a fresh wake signal and clears busy;
// a vessel already gone is a no-op.
func TestRequestRestartForcesSleepWithWakeSignal(t *testing.T) {
	stale := metav1.NewTime(time.Now().Add(-time.Hour))
	v := &poseidonv1alpha1.Vessel{
		ObjectMeta: metav1.ObjectMeta{Name: "session-1", Namespace: "poseidon"},
		Spec:       poseidonv1alpha1.VesselSpec{Chat: "own"},
		Status: poseidonv1alpha1.VesselStatus{
			Phase:            poseidonv1alpha1.VesselPhaseRunning,
			Chats:            map[string]poseidonv1alpha1.VesselChat{"own": {Activity: poseidonv1alpha1.VesselActivityBusy}},
			PodName:          "session-1",
			LastActivityTime: &stale,
		},
	}
	r := newTreeRouter(t, v)

	if err := r.RequestRestart(context.Background(), "session-1"); err != nil {
		t.Fatalf("RequestRestart: %v", err)
	}

	var got poseidonv1alpha1.Vessel
	if err := r.K8s.Get(context.Background(), client.ObjectKey{Namespace: "poseidon", Name: "session-1"}, &got); err != nil {
		t.Fatalf("get: %v", err)
	}
	if got.Status.Phase != poseidonv1alpha1.VesselPhaseSleeping {
		t.Fatalf("phase = %q, want Sleeping", got.Status.Phase)
	}
	// Fresh wake signal: the stamp must advance past the stale one so the operator
	// treats it as wakeSignaled.
	if got.Status.LastActivityTime == nil || !got.Status.LastActivityTime.After(stale.Time) {
		t.Fatalf("LastActivityTime = %v, want a fresh stamp after %v", got.Status.LastActivityTime, stale)
	}
	if got.Status.AnyBusy() {
		t.Fatalf("chats = %+v, want busy cleared", got.Status.Chats)
	}
	if err := r.RequestRestart(context.Background(), "nope"); err != nil {
		t.Fatalf("RequestRestart on a missing vessel: %v, want a no-op", err)
	}
}

func TestTouchActivityStampsLastActivityTime(t *testing.T) {
	stale := metav1.NewTime(time.Now().Add(-time.Hour))
	v := &poseidonv1alpha1.Vessel{
		ObjectMeta: metav1.ObjectMeta{Name: "session-touch", Namespace: "poseidon"},
		Status: poseidonv1alpha1.VesselStatus{
			Phase:            poseidonv1alpha1.VesselPhaseSleeping,
			PodName:          "session-touch-pod",
			LastActivityTime: &stale,
		},
	}
	r := newTreeRouter(t, v)

	r.TouchActivity(context.Background(), "session-touch")
	r.TouchActivity(context.Background(), "missing-vessel")

	var got poseidonv1alpha1.Vessel
	if err := r.K8s.Get(context.Background(), client.ObjectKey{Namespace: "poseidon", Name: "session-touch"}, &got); err != nil {
		t.Fatalf("get: %v", err)
	}
	if got.Status.LastActivityTime == nil || !got.Status.LastActivityTime.After(stale.Time) {
		t.Fatalf("LastActivityTime = %v, want fresh stamp after %v", got.Status.LastActivityTime, stale)
	}
	if got.Status.PodName != "session-touch-pod" {
		t.Fatalf("PodName = %q, want preserved", got.Status.PodName)
	}
}

func TestCreateVesselProfileIsolatesSharedCredentials(t *testing.T) {
	r := newTreeRouter(t)
	r.CredentialRefs = []poseidonv1alpha1.CredentialRef{{SecretRef: "shared-github-and-db"}}

	profiled, err := r.CreateVessel(context.Background(), vesselspec.Options{
		Harness: agentstest.Harness,
		Name:    "session-profiled",
		Profile: "narrow-review",
		OwnerID: "u-alice",
	}, false)
	if err != nil {
		t.Fatalf("CreateVessel profiled: %v", err)
	}
	if _, err := r.CreateVessel(context.Background(), vesselspec.Options{Harness: agentstest.Harness, Name: "session-nobody"},
		false); !errors.Is(err, ErrNoOwner) {
		t.Fatalf("CreateVessel without an owner id = %v, want ErrNoOwner", err)
	}
	if len(profiled.Spec.CredentialRefs) != 0 {
		t.Fatalf("profiled CredentialRefs = %+v, want empty (no shared fallback)", profiled.Spec.CredentialRefs)
	}

	callerLabels := map[string]string{"poseidon.codes/source": "test"}
	standard, err := r.CreateVessel(context.Background(), vesselspec.Options{
		Harness:    agentstest.Harness,
		Name:       "session-standard",
		OwnerID:    "u-alice",
		OwnerEmail: "Alice.Smith@example.com",
		Labels:     callerLabels,
	}, false)
	if err != nil {
		t.Fatalf("CreateVessel standard: %v", err)
	}
	if len(standard.Spec.CredentialRefs) != 1 || standard.Spec.CredentialRefs[0].SecretRef != "shared-github-and-db" {
		t.Fatalf("standard CredentialRefs = %+v, want shared default", standard.Spec.CredentialRefs)
	}
	if got := standard.Labels["poseidon.codes/source"]; got != "test" {
		t.Fatalf("source label = %q, want %q", got, "test")
	}
}

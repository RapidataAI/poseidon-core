package vesselspec

import (
	"encoding/json"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"
)

func TestCredentialPredicates(t *testing.T) {
	started := metav1.NewTime(time.Date(2026, 5, 1, 12, 0, 10, 750_000_000, time.UTC))
	// Round-trip through JSON to verify whole-second metav1.Time serialization.
	raw, err := json.Marshal(poseidonv1alpha1.Vessel{
		Status: poseidonv1alpha1.VesselStatus{
			Phase:     poseidonv1alpha1.VesselPhaseRunning,
			StartTime: &started,
		},
	})
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var roundTripped poseidonv1alpha1.Vessel
	if err := json.Unmarshal(raw, &roundTripped); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}

	// Same-second change must still mark the running pod stale after JSON round-trip.
	sameSec := CredentialChangedAtValue(started.Time, roundTripped.Status.StartTime)
	roundTripped.Annotations = map[string]string{CredentialChangedAtAnnotation: sameSec}
	if !CredentialStale(&roundTripped) {
		t.Fatalf("CredentialStale = false for same-second stamp %q vs StartTime %v", sameSec, roundTripped.Status.StartTime)
	}
	if !ReassignBlocked(&roundTripped) {
		t.Fatalf("ReassignBlocked = false when CredentialStale is true")
	}

	// A pod started two seconds later is no longer stale.
	later := metav1.NewTime(started.Time.Add(2 * time.Second).Truncate(time.Second))
	roundTripped.Status.StartTime = &later
	if CredentialStale(&roundTripped) {
		t.Fatalf("CredentialStale = true for pod started after change (%v vs %q)", later, sameSec)
	}

	// Non-running phases are never stale.
	for _, phase := range []poseidonv1alpha1.VesselPhase{
		"",
		poseidonv1alpha1.VesselPhaseSleeping,
		poseidonv1alpha1.VesselPhaseFailed,
	} {
		v := &poseidonv1alpha1.Vessel{
			ObjectMeta: metav1.ObjectMeta{Annotations: map[string]string{CredentialChangedAtAnnotation: sameSec}},
			Status:     poseidonv1alpha1.VesselStatus{Phase: phase, StartTime: &started},
		}
		if CredentialStale(v) {
			t.Errorf("phase %s: CredentialStale = true, want false", phase)
		}
	}

	// NeedsOwnerCredential blocks regardless of phase.
	v := &poseidonv1alpha1.Vessel{
		ObjectMeta: metav1.ObjectMeta{Annotations: map[string]string{NeedsOwnerCredentialAnnotation: "true"}},
		Status:     poseidonv1alpha1.VesselStatus{Phase: poseidonv1alpha1.VesselPhaseSleeping},
	}
	if !NeedsOwnerCredential(v) || !ReassignBlocked(v) {
		t.Fatalf("expected NeedsOwnerCredential and ReassignBlocked true for sleeping reassigned vessel")
	}
}

func TestBusyForReassign(t *testing.T) {
	now := time.Now()
	hb := metav1.NewTime(now)
	oldHB := metav1.NewTime(now.Add(-10 * time.Minute))
	cases := []struct {
		name string
		st   poseidonv1alpha1.VesselStatus
		want bool
	}{
		{"idle", poseidonv1alpha1.VesselStatus{Chats: map[string]poseidonv1alpha1.VesselChat{"own": {Activity: poseidonv1alpha1.VesselActivityIdle}}}, false},
		{"a busy turn in another chat", poseidonv1alpha1.VesselStatus{Chats: map[string]poseidonv1alpha1.VesselChat{
			"own": {Activity: poseidonv1alpha1.VesselActivityIdle}, "cht_b": {Session: "cht_b", Activity: poseidonv1alpha1.VesselActivityBusy}}}, true},
		{"subagents", poseidonv1alpha1.VesselStatus{Chats: map[string]poseidonv1alpha1.VesselChat{"own": {Subagents: 1}}}, true},
		{"an ended chat's busy turn", poseidonv1alpha1.VesselStatus{Chats: map[string]poseidonv1alpha1.VesselChat{
			"cht_b": {Session: "cht_b", Activity: poseidonv1alpha1.VesselActivityBusy, End: true}}}, false},
		{"run in flight", poseidonv1alpha1.VesselStatus{RunHeartbeat: &hb}, true},
		{"stale run heartbeat", poseidonv1alpha1.VesselStatus{RunHeartbeat: &oldHB}, false},
		{"pending prompt", poseidonv1alpha1.VesselStatus{PendingPrompts: []poseidonv1alpha1.QueuedPrompt{{ID: "1"}}}, true},
		{"pending run", poseidonv1alpha1.VesselStatus{PendingRuns: []poseidonv1alpha1.QueuedRun{{RunID: 1}}}, true},
		{"sleeping with pending wake", poseidonv1alpha1.VesselStatus{Phase: poseidonv1alpha1.VesselPhaseSleeping, LastActivityTime: &hb}, true},
		{"sleeping with old activity", poseidonv1alpha1.VesselStatus{Phase: poseidonv1alpha1.VesselPhaseSleeping, LastActivityTime: &oldHB}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			v := &poseidonv1alpha1.Vessel{Status: tc.st}
			if got := BusyForReassign(v, now); got != tc.want {
				t.Fatalf("BusyForReassign = %v, want %v", got, tc.want)
			}
		})
	}
}

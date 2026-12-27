package controller

import (
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"
)

// Work outliving the agent's turn must hold both the idle timer and safe-to-evict
// (one without the other still parks the vessel); a stale heartbeat stays reclaimable.
func TestIdleAndEvictionPins(t *testing.T) {
	now := time.Now()
	ago := func(d time.Duration) *metav1.Time { t := metav1.NewTime(now.Add(-d)); return &t }
	stale, fresh := ago(2*time.Hour), ago(time.Minute)
	idle, busy := poseidonv1alpha1.VesselActivityIdle, poseidonv1alpha1.VesselActivityBusy
	for _, tc := range []struct {
		name      string
		spec      poseidonv1alpha1.VesselSpec
		chat      poseidonv1alpha1.VesselChat
		status    poseidonv1alpha1.VesselStatus
		wantIdle  bool
		wantEvict string
	}{
		{name: "long idle, nothing pinning", chat: poseidonv1alpha1.VesselChat{Activity: idle},
			wantIdle: true, wantEvict: evictAllowed},
		{name: "busy with a fresh heartbeat", chat: poseidonv1alpha1.VesselChat{Activity: busy, LastActive: fresh},
			wantEvict: evictBlocked},
		{name: "stuck busy with a stale heartbeat", chat: poseidonv1alpha1.VesselChat{Activity: busy, LastActive: stale},
			wantIdle: true, wantEvict: evictBlocked},
		{name: "a fresh heartbeat counts only while busy", chat: poseidonv1alpha1.VesselChat{Activity: idle, LastActive: fresh},
			wantIdle: true, wantEvict: evictAllowed},
		{name: "an ended chat's turn holds nothing", chat: poseidonv1alpha1.VesselChat{Activity: busy, LastActive: fresh, End: true},
			wantIdle: true, wantEvict: evictAllowed},
		{name: "waiting on the user", chat: poseidonv1alpha1.VesselChat{Activity: poseidonv1alpha1.VesselActivityWaiting},
			wantIdle: true, wantEvict: evictAllowed},
		{name: "keepWarm", spec: poseidonv1alpha1.VesselSpec{KeepWarm: true},
			wantEvict: evictBlocked},
		{name: "an unexpired keepWarmUntil", spec: poseidonv1alpha1.VesselSpec{KeepWarmUntil: ago(-time.Hour)},
			wantEvict: evictBlocked},
		{name: "a lapsed keepWarmUntil", spec: poseidonv1alpha1.VesselSpec{KeepWarmUntil: ago(time.Minute)},
			wantIdle: true, wantEvict: evictAllowed},
		{name: "subagents in flight", chat: poseidonv1alpha1.VesselChat{Activity: idle, Subagents: 2, LastActive: fresh},
			wantEvict: evictBlocked},
		{name: "a leaked subagent count ages out", chat: poseidonv1alpha1.VesselChat{Activity: idle, Subagents: 1, LastActive: stale},
			wantIdle: true, wantEvict: evictBlocked},
		{name: "background work past the idle timeout, inside the hold", chat: poseidonv1alpha1.VesselChat{Activity: idle, BackgroundTasks: 1, LastActive: ago(time.Hour)},
			wantEvict: evictBlocked},
		{name: "background work past the hold", chat: poseidonv1alpha1.VesselChat{Activity: idle, BackgroundTasks: 1, LastActive: ago(poseidonv1alpha1.BackgroundTaskHold + time.Minute)},
			wantIdle: true, wantEvict: evictBlocked},
		{name: "a write-run heartbeating", chat: poseidonv1alpha1.VesselChat{Activity: idle}, status: poseidonv1alpha1.VesselStatus{RunHeartbeat: ago(30 * time.Second)},
			wantEvict: evictBlocked},
		{name: "a run heartbeat past its TTL releases the node", chat: poseidonv1alpha1.VesselChat{Activity: idle}, status: poseidonv1alpha1.VesselStatus{RunHeartbeat: ago(poseidonv1alpha1.RunHeartbeatTTL + time.Minute)},
			wantEvict: evictAllowed},
		{name: "a run heartbeat past its TTL and the idle timeout", chat: poseidonv1alpha1.VesselChat{Activity: idle}, status: poseidonv1alpha1.VesselStatus{RunHeartbeat: ago(time.Hour)},
			wantIdle: true, wantEvict: evictAllowed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			v := &poseidonv1alpha1.Vessel{Spec: tc.spec, Status: tc.status}
			v.Spec.TimeoutMinutes = 30
			v.Spec.Chat = "own"
			v.Status.Chats = map[string]poseidonv1alpha1.VesselChat{"own": tc.chat}
			v.Status.LastActivityTime = stale
			if got := idleExpired(v); got != tc.wantIdle {
				t.Errorf("idleExpired = %v, want %v", got, tc.wantIdle)
			}
			if got := safeToEvictFor(v); got != tc.wantEvict {
				t.Errorf("safeToEvictFor = %q, want %q", got, tc.wantEvict)
			}
			if got := interactivePodAnnotations(v)[safeToEvictAnnotation]; got != tc.wantEvict {
				t.Errorf("annotation = %q, want %q", got, tc.wantEvict)
			}
		})
	}
}

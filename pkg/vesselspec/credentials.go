package vesselspec

import (
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"
)

const (
	// CredentialChangedAtAnnotation stamps when a vessel's credential changed: a running pod
	// started before it still holds the previous person's token.
	CredentialChangedAtAnnotation = "poseidon.codes/credential-changed-at"
	// NeedsOwnerCredentialAnnotation marks a reassigned vessel whose previous owner's credential
	// was stripped; it stays asleep until the new owner claims it with their own credential.
	NeedsOwnerCredentialAnnotation = "poseidon.codes/needs-owner-credential"
)

// NeedsOwnerCredential reports whether v awaits its new owner's credential before waking.
func NeedsOwnerCredential(v *poseidonv1alpha1.Vessel) bool {
	return v != nil && v.Annotations[NeedsOwnerCredentialAnnotation] == "true"
}

// CredentialStale reports whether v's running pod started before its credential changed.
// Non-running vessels have no live pod to stale, so they return false.
func CredentialStale(v *poseidonv1alpha1.Vessel) bool {
	if v == nil || v.Status.Phase != poseidonv1alpha1.VesselPhaseRunning || v.Status.StartTime == nil {
		return false
	}
	raw := v.Annotations[CredentialChangedAtAnnotation]
	if raw == "" {
		return false
	}
	changed, err := time.Parse(time.RFC3339, raw)
	if err != nil {
		return false
	}
	return changed.After(v.Status.StartTime.Time)
}

// ReassignBlocked reports whether v must not be woken, queued, or proxied because it awaits the
// new owner's credential or its running pod still holds the previous owner's credential.
func ReassignBlocked(v *poseidonv1alpha1.Vessel) bool {
	return NeedsOwnerCredential(v) || CredentialStale(v)
}

// BusyForReassign reports whether v has active, queued, or waking work that blocks ownership transfer.
func BusyForReassign(v *poseidonv1alpha1.Vessel, now time.Time) bool {
	if v == nil {
		return false
	}
	if v.Status.Phase != poseidonv1alpha1.VesselPhaseRunning &&
		v.Status.LastActivityTime != nil && now.Sub(v.Status.LastActivityTime.Time) < time.Minute {
		return true
	}
	return v.Status.AnyBusy() || v.Status.RunInFlight(now) ||
		len(v.Status.PendingPrompts) > 0 || len(v.Status.PendingRuns) > 0
}

// CredentialChangedAtValue formats the RFC3339 timestamp for CredentialChangedAtAnnotation,
// advancing past start by one second so whole-second metav1.Time rounding stays strictly stale.
func CredentialChangedAtValue(now time.Time, start *metav1.Time) string {
	ts := now.UTC().Truncate(time.Second)
	if start != nil {
		minAfter := start.Time.UTC().Truncate(time.Second).Add(time.Second)
		if ts.Before(minAfter) {
			ts = minAfter
		}
	}
	return ts.Format(time.RFC3339)
}

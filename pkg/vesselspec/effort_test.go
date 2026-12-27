package vesselspec

import (
	"testing"

	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"
)

func TestParseEffort(t *testing.T) {
	for in, want := range map[string]poseidonv1alpha1.VesselEffort{
		"":        "",
		"low":     poseidonv1alpha1.VesselEffortLow,
		" XHigh ": poseidonv1alpha1.VesselEffortXHigh,
		"MAX":     poseidonv1alpha1.VesselEffortMax,
		// Not a rung above max: the harness's xhigh-plus-workflows composite,
		// and the ladder's last entry.
		"Ultracode": poseidonv1alpha1.VesselEffortUltracode,
	} {
		got, err := ParseEffort(in)
		if err != nil || got != want {
			t.Errorf("ParseEffort(%q) = %q, %v — want %q", in, got, err, want)
		}
	}
	// Rejected rather than dropped: the harness only warns on a bad --effort and
	// runs anyway, so a typo that got through would look like it took.
	if _, err := ParseEffort("ultra"); err == nil {
		t.Error("ParseEffort(ultra) should fail")
	}
}

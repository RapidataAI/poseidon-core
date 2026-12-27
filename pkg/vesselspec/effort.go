package vesselspec

import (
	"fmt"
	"slices"
	"strings"

	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"
)

// EffortEnvVar launches every harness's session at a reasoning effort; unset is the model's own default.
// Never a CLI's own effort variable: a CLI may export its own into every tool and hook subprocess.
const EffortEnvVar = "POSEIDON_EFFORT"

var efforts = []poseidonv1alpha1.VesselEffort{
	poseidonv1alpha1.VesselEffortLow,
	poseidonv1alpha1.VesselEffortMedium,
	poseidonv1alpha1.VesselEffortHigh,
	poseidonv1alpha1.VesselEffortXHigh,
	poseidonv1alpha1.VesselEffortMax,
	poseidonv1alpha1.VesselEffortUltracode,
}

// Efforts is the selectable ladder in picker order; `ultracode` trails max without being stronger
// (xhigh reasoning plus self-orchestrated multi-agent workflows).
func Efforts() []poseidonv1alpha1.VesselEffort { return slices.Clone(efforts) }

// ParseEffort validates a wire string. Empty is valid and means "leave the
// harness on the model's default effort", so a client that never sends the field
// keeps working. Unknown values are rejected rather than dropped: the harness
// only warns on a bad --effort and runs anyway, so a typo would otherwise look
// like it took.
func ParseEffort(s string) (poseidonv1alpha1.VesselEffort, error) {
	e := poseidonv1alpha1.VesselEffort(strings.ToLower(strings.TrimSpace(s)))
	if e == "" {
		return "", nil
	}
	if slices.Contains(efforts, e) {
		return e, nil
	}
	return "", fmt.Errorf("unknown effort %q — expected one of low, medium, high, xhigh, max, ultracode", s)
}

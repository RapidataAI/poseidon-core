// Package vesselspec is the single source of truth for assembling Vessel CRs.
// The gateway's entry surfaces (chat, GitHub, web dashboard, CLI) and the
// operator all consume this package, so a spec default is a one-place change
// instead of a hunt across four hand-rolled VesselSpec literals.
package vesselspec

import (
	"fmt"
	"strings"

	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"
)

// ModelEnvVar is the pod-wide model every harness's wrapper launches on unless a
// workdir's .poseidon-model overrides it; unset leaves the wrapper's own default.
const ModelEnvVar = "POSEIDON_MODEL"

// ParseAgentMode validates a wire string. Empty defaults to "build" so older
// clients keep working; unknown values return an error.
func ParseAgentMode(s string) (poseidonv1alpha1.VesselAgentMode, error) {
	m := poseidonv1alpha1.VesselAgentMode(strings.ToLower(strings.TrimSpace(s)))
	switch m {
	case "":
		return poseidonv1alpha1.VesselAgentModeBuild, nil
	case poseidonv1alpha1.VesselAgentModeBuild, poseidonv1alpha1.VesselAgentModePlan:
		return m, nil
	default:
		return "", fmt.Errorf("unknown agentMode %q — expected 'build' or 'plan'", s)
	}
}

// AgentModeString returns the agent mode as a wire string, defaulting to
// "build" when unset so CRs created before the field existed (and `kubectl
// apply` paths where the CRD default hasn't been populated yet) behave
// consistently.
func AgentModeString(m poseidonv1alpha1.VesselAgentMode) string {
	if m == "" {
		m = poseidonv1alpha1.VesselAgentModeBuild
	}
	return string(m)
}

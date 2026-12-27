package controller

import (
	"encoding/json"
	"fmt"
	"maps"
	"strings"

	corev1 "k8s.io/api/core/v1"
)

// PodScheduling pins the agent-shaped pods the operator creates — vessels and
// module workloads — to a node pool. The zero value
// adds no constraint, which keeps the pod shape byte-for-byte what it was
// before the knob existed.
//
// Vessels are developer machines (multi-core bursts, a memory limit far above
// the request, a privileged dind sidecar), so a deployment gives them a tainted
// pool of their own rather than packing them next to production services. The
// balloon Deployment in the chart carries the same selector, so the spare
// capacity it reserves is on that pool too.
type PodScheduling struct {
	NodeSelector map[string]string
	Tolerations  []corev1.Toleration
}

// ParsePodScheduling decodes the operator's POSEIDON_VESSEL_NODE_SELECTOR (a
// JSON object) and POSEIDON_VESSEL_TOLERATIONS (a JSON array of core/v1
// Tolerations, the same field names as a pod manifest). Blank input is no
// constraint; malformed input is an error so a typo can't silently schedule
// every vessel onto the wrong pool.
func ParsePodScheduling(nodeSelectorJSON, tolerationsJSON string) (PodScheduling, error) {
	var s PodScheduling
	if v := strings.TrimSpace(nodeSelectorJSON); v != "" {
		if err := json.Unmarshal([]byte(v), &s.NodeSelector); err != nil {
			return PodScheduling{}, fmt.Errorf("node selector: %w", err)
		}
	}
	if v := strings.TrimSpace(tolerationsJSON); v != "" {
		if err := json.Unmarshal([]byte(v), &s.Tolerations); err != nil {
			return PodScheduling{}, fmt.Errorf("tolerations: %w", err)
		}
	}
	return s, nil
}

// apply stamps the constraint onto a pod spec. Copies rather than aliases, so
// mutating one built pod can never leak into the next one built from the same
// reconciler.
func (s PodScheduling) apply(spec *corev1.PodSpec) {
	if len(s.NodeSelector) > 0 {
		spec.NodeSelector = maps.Clone(s.NodeSelector)
	}
	if len(s.Tolerations) > 0 {
		spec.Tolerations = append(spec.Tolerations, s.Tolerations...)
	}
}

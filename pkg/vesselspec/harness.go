package vesselspec

import (
	"fmt"
	"regexp"
	"strings"

	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
)

// agentID is the shape every harness and provider id takes; it matches the CRD's patterns.
var agentID = regexp.MustCompile(`^[a-z][a-z0-9]*(-[a-z0-9]+)*$`)

func parseAgentID(what, s string) (string, error) {
	id := strings.ToLower(strings.TrimSpace(s))
	if id == "" || (len(id) <= 63 && agentID.MatchString(id)) {
		return id, nil
	}
	return "", fmt.Errorf("invalid %s %q (want lower-case words joined by '-')", what, s)
}

// ParseHarness validates a wire harness string's shape; empty names no harness, which the caller resolves.
// Whether an id runs here is the agents registry's call (an id needs a module claiming it).
func ParseHarness(s string) (poseidonv1alpha1.VesselHarness, error) {
	id, err := parseAgentID("harness", s)
	return poseidonv1alpha1.VesselHarness(id), err
}

// ParseProvider validates a wire provider string's shape; empty or either native spelling is
// moduleapi.NativeProvider. Whether an id runs here, and with which harness, is the agents registry's call.
func ParseProvider(s string) (poseidonv1alpha1.VesselProvider, error) {
	id, err := parseAgentID("provider", s)
	if err == nil && (id == "" || moduleapi.IsNativeProvider(id)) {
		id = moduleapi.NativeProvider
	}
	return poseidonv1alpha1.VesselProvider(id), err
}

// CanonicalProvider spells either native spelling as moduleapi.NativeProvider; any other value, "" included, is kept.
func CanonicalProvider(p poseidonv1alpha1.VesselProvider) poseidonv1alpha1.VesselProvider {
	if moduleapi.IsNativeProvider(string(p)) {
		return moduleapi.NativeProvider
	}
	return p
}

package v1alpha1

import (
	"fmt"
	"slices"
	"strings"
)

var (
	reservedExposurePorts = []int32{2375, 3000, 7681, 8930, 8931}
	reservedExposureNames = []string{"www", "code", "recording"}
)

// ReservedExposurePorts are served by the session pod itself.
func ReservedExposurePorts() []int32 { return slices.Clone(reservedExposurePorts) }

// ReservedExposureNames route to the pod's own servers or are refused by the CRD.
func ReservedExposureNames() []string { return slices.Clone(reservedExposureNames) }

var reservedExposurePrefixes = []string{"ves-", "session-", "node-", "t-", "cli-"}

// ValidateUserExposure rejects names and ports reserved for the session pod or vessel host routing.
func ValidateUserExposure(name string, port int32) error {
	if slices.Contains(reservedExposureNames, name) ||
		slices.ContainsFunc(reservedExposurePrefixes, func(p string) bool { return strings.HasPrefix(name, p) }) {
		return fmt.Errorf("name %q is reserved", name)
	}
	if port < 1024 || port > 65535 {
		return fmt.Errorf("port must be between 1024 and 65535")
	}
	if slices.Contains(reservedExposurePorts, port) {
		return fmt.Errorf("port %d is reserved for the session pod", port)
	}
	return nil
}

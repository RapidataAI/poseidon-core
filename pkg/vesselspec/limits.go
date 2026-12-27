package vesselspec

import (
	"fmt"
	"log/slog"
	"slices"

	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"
)

// The Vessel CRD's caps on spec.moduleImages and spec.exposedPorts (api/v1alpha1/vessel_types.go).
const (
	MaxModuleImages = 32
	MaxExposedPorts = 10
)

// CheckVesselLimits refuses module images and exposures no Vessel spec could hold. devStack counts as Exposures
// returns it; a module exposure sharing a name or port with an earlier one is dropped and warned about, as vessels do.
func CheckVesselLimits(moduleImages int, devStack, modules []poseidonv1alpha1.ExposedPort) error {
	if moduleImages > MaxModuleImages {
		return fmt.Errorf("%d modules ship a vessel image; a Vessel mounts at most %d", moduleImages, MaxModuleImages)
	}
	kept := slices.Clone(devStack)
	for _, p := range modules {
		i := slices.IndexFunc(kept, func(q poseidonv1alpha1.ExposedPort) bool { return q.Name == p.Name || q.Port == p.Port })
		if i < 0 {
			kept = append(kept, p)
			continue
		}
		if q := kept[i]; q.Name != p.Name || q.Port != p.Port || q.SSOEnabled() != p.SSOEnabled() {
			slog.Warn("vessel exposure collides with an earlier one; the earlier one wins",
				"exposure", p.Name, "port", p.Port, "kept_exposure", q.Name, "kept_port", q.Port)
		}
	}
	if len(kept) > MaxExposedPorts {
		return fmt.Errorf("%d exposures between the deployment's dev stack and its modules; a Vessel takes at most %d",
			len(kept), MaxExposedPorts)
	}
	return nil
}

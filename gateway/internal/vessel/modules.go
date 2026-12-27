package vessel

import (
	"maps"
	"slices"

	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
	"github.com/RapidataAI/poseidon-core/pkg/vesselspec"
)

// ModuleVessels are the images and exposures a new vessel takes from the running modules' parts, in id
// order: ref is Helm's images.modules reference, and without a session base domain nothing is exposed.
func ModuleVessels(
	parts map[string]moduleapi.VesselPart, ref string, exposed bool,
) ([]poseidonv1alpha1.ModuleImage, []poseidonv1alpha1.ExposedPort) {
	var images []poseidonv1alpha1.ModuleImage
	var ports []poseidonv1alpha1.ExposedPort
	for _, id := range slices.Sorted(maps.Keys(parts)) {
		images = append(images, poseidonv1alpha1.ModuleImage{ID: id, Image: vesselspec.ModuleImageRef(ref, id)})
		if !exposed {
			continue
		}
		for _, e := range parts[id].Exposures {
			sso := !e.Public
			ports = append(ports, poseidonv1alpha1.ExposedPort{Name: e.Name, Port: e.Port, SSO: &sso})
		}
	}
	return images, ports
}

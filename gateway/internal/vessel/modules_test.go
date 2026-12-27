package vessel

import (
	"reflect"
	"testing"

	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
)

// A new vessel mounts every running module's image in id order and exposes its servers beside the
// deployment's own, which keep a name or port they already hold; without a base domain nothing is exposed.
func TestRouterModuleDefaults(t *testing.T) {
	off := false
	parts := map[string]moduleapi.VesselPart{
		"zeta":    {},
		"browser": {Exposures: []moduleapi.Exposure{{Name: "recording", Port: 8930, Public: true}, {Name: "api", Port: 9000}}},
	}
	images := []poseidonv1alpha1.ModuleImage{
		{ID: "browser", Image: "reg/poseidon-module-browser:v2"}, {ID: "zeta", Image: "reg/poseidon-module-zeta:v2"},
	}
	devStack := []poseidonv1alpha1.ExposedPort{{Name: "api", Port: 5000, SSO: &off}}
	for _, tc := range []struct {
		name       string
		exposed    bool
		parts      map[string]moduleapi.VesselPart
		wantImages []poseidonv1alpha1.ModuleImage
		wantPorts  []poseidonv1alpha1.ExposedPort
	}{
		{"no modules", true, nil, nil, devStack},
		{"exposed", true, parts, images, append(devStack, poseidonv1alpha1.ExposedPort{Name: "recording", Port: 8930, SSO: &off})},
		{"no base domain", false, parts, images, devStack},
	} {
		r := &Router{ExposedPorts: devStack, Modules: func() ([]poseidonv1alpha1.ModuleImage, []poseidonv1alpha1.ExposedPort) {
			return ModuleVessels(tc.parts, "reg/poseidon-module-{id}:v2", tc.exposed)
		}}
		d := r.defaults()
		if !reflect.DeepEqual(d.ModuleImages, tc.wantImages) || !reflect.DeepEqual(d.ExposedPorts, tc.wantPorts) {
			t.Errorf("%s: images %v ports %v", tc.name, d.ModuleImages, d.ExposedPorts)
		}
	}
}

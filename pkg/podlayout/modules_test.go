package podlayout

import (
	"flag"
	"os"
	"path/filepath"
	"testing"

	corev1 "k8s.io/api/core/v1"
	"sigs.k8s.io/yaml"

	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"
)

var updateModuleGoldens = flag.Bool("update-module-goldens", false, "rewrite testdata/modules-*.yaml")

// A vessel pod with modules mounts each one beside the platform, in both mount modes; without, nothing changes.
func TestWithModules(t *testing.T) {
	mods := []poseidonv1alpha1.ModuleImage{
		{ID: "browser", Image: "reg/poseidon-module-browser:v1"},
		{ID: "fixture", Image: "reg/poseidon-module-fixture:v1"},
	}
	for name, tc := range map[string]struct {
		mods []poseidonv1alpha1.ModuleImage
		mode PlatformMount
	}{
		"none":  {nil, PlatformMountImage},
		"image": {mods, PlatformMountImage},
		"copy":  {mods, PlatformMountCopy},
	} {
		t.Run(name, func(t *testing.T) {
			spec := corev1.PodSpec{Containers: []corev1.Container{{Name: "agent", Image: "org"}, {Name: "dind", Image: "docker"}}}
			WithPlatform(&spec, "org", "reg/poseidon-platform:v1", tc.mode, corev1.ResourceRequirements{})
			WithModules(&spec, "org", tc.mods, tc.mode, corev1.ResourceRequirements{})
			got, err := yaml.Marshal(spec)
			if err != nil {
				t.Fatal(err)
			}
			path := filepath.Join("testdata", "modules-"+name+".yaml")
			if *updateModuleGoldens {
				if err := os.WriteFile(path, got, 0o644); err != nil {
					t.Fatal(err)
				}
			}
			want, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if string(got) != string(want) {
				t.Errorf("pod spec drifted from %s (-update-module-goldens):\n%s", path, got)
			}
		})
	}
}

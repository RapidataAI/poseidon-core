package controller

import (
	"context"
	"slices"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"
	"github.com/RapidataAI/poseidon-core/pkg/k8stest"
)

// A waking vessel moves to the operator's images, its enabled modules and their exposures, with its pack
// snapshot's image and the gateway's note marker, unless the switch is off, it is pinned, it runs another
// repository's image or is already current.
func TestRepinOnWake(t *testing.T) {
	const (
		oldImage, newImage       = "reg/poseidon-org-example:2026.11.10", "reg/poseidon-org-example:2026.11.13"
		oldPlatform, newPlatform = "reg/poseidon-platform:2026.11.10", "reg/poseidon-platform:2026.11.13"
		oldModule, newModule     = "reg/poseidon-module-browser:2026.11.10", "reg/poseidon-module-browser:2026.11.13"
	)
	on := []string{"browser"}
	off := false
	recording := poseidonv1alpha1.ExposedPort{Name: "recording", Port: 8930, SSO: &off}
	for _, tc := range []struct {
		name               string
		off                bool
		image, platform    string
		module             string
		annotations        map[string]string
		modules            []string // the operator's enabled set
		wantImage, wantPin string
		wantModule         string
		wantNote           bool
	}{
		{"moves", false, oldImage, oldPlatform, oldModule, nil, on, newImage, newPlatform, newModule, true},
		{"switch off", true, oldImage, oldPlatform, oldModule, nil, on, oldImage, oldPlatform, oldModule, false},
		{"pinned", false, oldImage, oldPlatform, oldModule, map[string]string{PinPlatformAnnotation: "true"}, on,
			oldImage, oldPlatform, oldModule, false},
		{"registry path moved", false, "old/example/poseidon-org-example:2026.11.10", "old/example/poseidon-platform:2026.11.10", "",
			nil, on, newImage, newPlatform, newModule, true},
		{"custom image", false, "reg/team-image:v1", oldPlatform, oldModule, nil, on, "reg/team-image:v1", oldPlatform, oldModule, false},
		{"no recorded platform", false, oldImage, "", "", nil, on, oldImage, "", "", false},
		{"already current", false, newImage, newPlatform, newModule, nil, on, newImage, newPlatform, newModule, false},
		{"spawned before modules", false, oldImage, oldPlatform, "", nil, on, newImage, newPlatform, newModule, true},
		{"module switched on", false, newImage, newPlatform, "", nil, on, newImage, newPlatform, newModule, false},
		{"module switched off", false, newImage, newPlatform, newModule, nil, nil, newImage, newPlatform, "", false},
	} {
		v := &poseidonv1alpha1.Vessel{
			ObjectMeta: metav1.ObjectMeta{Name: "ves-a", Namespace: "s", Annotations: tc.annotations},
			Spec: poseidonv1alpha1.VesselSpec{Image: tc.image, PlatformImage: tc.platform,
				Snapshot: &poseidonv1alpha1.Snapshot{Image: tc.image}},
		}
		v.Spec.ExposedPorts = []poseidonv1alpha1.ExposedPort{{Name: "api", Port: 5000}}
		if tc.module != "" {
			v.Spec.ModuleImages = []poseidonv1alpha1.ModuleImage{{ID: "browser", Image: tc.module}}
			v.Spec.ExposedPorts = append(v.Spec.ExposedPorts, recording)
		}
		c := k8stest.NewBuilder().WithObjects(v.DeepCopy()).Build()
		if err := c.Get(context.Background(), client.ObjectKeyFromObject(v), v); err != nil {
			t.Fatal(err)
		}
		r := &VesselReconciler{Client: c, Platform: VesselPlatformConfig{RepinPlatformOnWake: !tc.off, VesselImage: newImage,
			PlatformImage: newPlatform, ModuleImage: "reg/poseidon-module-{id}:2026.11.13",
			Modules: []VesselModule{{ID: "browser", Enabled: tc.modules != nil, Exposures: []poseidonv1alpha1.ExposedPort{recording}}}},
			Exposure: ExposureSettings{BaseDomain: "s.example"}}
		if err := r.repinOnWake(context.Background(), v, true); err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		var got poseidonv1alpha1.Vessel
		if err := c.Get(context.Background(), client.ObjectKeyFromObject(v), &got); err != nil {
			t.Fatal(err)
		}
		_, note := got.Annotations[PlatformRepinnedAnnotation]
		gotModule := ""
		if len(got.Spec.ModuleImages) > 0 {
			gotModule = got.Spec.ModuleImages[0].Image
		}
		var ports []string
		for _, p := range got.Spec.ExposedPorts {
			ports = append(ports, p.Name)
		}
		wantPorts := []string{"api"}
		if tc.wantModule != "" {
			wantPorts = append(wantPorts, "recording")
		}
		if gotModule != tc.wantModule || !slices.Equal(ports, wantPorts) {
			t.Errorf("%s: module %q ports %v, want %q %v", tc.name, gotModule, ports, tc.wantModule, wantPorts)
		}
		if got.Spec.Image != tc.wantImage || got.Spec.PlatformImage != tc.wantPin || got.Spec.Snapshot.Image != tc.wantImage ||
			note != tc.wantNote || (note && got.Annotations[PlatformRepinnedAnnotation] != newPlatform) {
			t.Errorf("%s: image %q platform %q snapshot %q note %v %q", tc.name, got.Spec.Image, got.Spec.PlatformImage,
				got.Spec.Snapshot.Image, note, got.Annotations[PlatformRepinnedAnnotation])
		}
	}
}

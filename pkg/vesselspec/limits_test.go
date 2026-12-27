package vesselspec

import (
	"fmt"
	"testing"

	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"
)

func TestCheckVesselLimits(t *testing.T) {
	port := func(name string, p int32) poseidonv1alpha1.ExposedPort {
		return poseidonv1alpha1.ExposedPort{Name: name, Port: p}
	}
	var eleven []poseidonv1alpha1.ExposedPort
	for i := range 11 {
		eleven = append(eleven, port(fmt.Sprintf("p%d", i), int32(4000+i)))
	}
	for _, tc := range []struct {
		name     string
		images   int
		devStack []poseidonv1alpha1.ExposedPort
		ports    []poseidonv1alpha1.ExposedPort
		wantErr  bool
	}{
		{"within the caps", MaxModuleImages, nil, eleven[:MaxExposedPorts], false},
		{"the same exposure twice counts once", 1, nil, append(eleven[:MaxExposedPorts:MaxExposedPorts], eleven[0]), false},
		{"too many module images", MaxModuleImages + 1, nil, nil, true},
		{"too many exposures", 0, eleven[:5], eleven[5:], true},
		{"a colliding module exposure is dropped, not counted", 0, eleven[:MaxExposedPorts], []poseidonv1alpha1.ExposedPort{port("p0", 5000), port("x", 4001)}, false},
		{"dev-stack entries sharing a port all count", 0, append(eleven[:MaxExposedPorts:MaxExposedPorts], port("p10", 4000)), nil, true},
	} {
		if err := CheckVesselLimits(tc.images, tc.devStack, tc.ports); (err != nil) != tc.wantErr {
			t.Errorf("%s: CheckVesselLimits = %v, wantErr %v", tc.name, err, tc.wantErr)
		}
	}
}

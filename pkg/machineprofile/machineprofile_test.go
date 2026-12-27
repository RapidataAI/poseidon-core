package machineprofile

import (
	"testing"

	corev1 "k8s.io/api/core/v1"
)

const sample = `[
  {"name":"highmem","label":"High memory (104 GB)","switchable":true,
   "resources":{"requests":{"cpu":"8","memory":"104Gi"},"limits":{"cpu":"16","memory":"104Gi"}},
   "nodeSelector":{"cloud.google.com/compute-class":"poseidon-vessel-highmem"}},
  {"name":"gpu-l4","label":"GPU (NVIDIA L4)","storageClass":"standard-rwo",
   "resources":{"limits":{"nvidia.com/gpu":"1","memory":"48Gi"}}}
]`

func TestParse(t *testing.T) {
	s, err := Parse(sample)
	if err != nil {
		t.Fatal(err)
	}
	hm, ok := s.Lookup("highmem")
	if !ok || !hm.Switchable || hm.Resources.Limits.Memory().String() != "104Gi" {
		t.Fatalf("highmem = %+v, %v", hm, ok)
	}
	gpu, _ := s.Lookup("gpu-l4")
	if q := gpu.Resources.Limits[corev1.ResourceName("nvidia.com/gpu")]; q.String() != "1" {
		t.Fatalf("gpu limit = %s", q.String())
	}
	if got := s.Options(); len(got) != 3 || got[0].Name != Standard {
		t.Fatalf("options = %+v", got)
	}
}

func TestParseRejects(t *testing.T) {
	for name, raw := range map[string]string{
		"malformed":          `{`,
		"standard redefined": `[{"name":"standard"}]`,
		"unnamed":            `[{"label":"x"}]`,
		"duplicate":          `[{"name":"a"},{"name":"a"}]`,
		"bad quantity":       `[{"name":"a","resources":{"limits":{"memory":"lots"}}}]`,
	} {
		if _, err := Parse(raw); err == nil {
			t.Errorf("%s: want error", name)
		}
	}
	if s, err := Parse("  "); err != nil || len(s.Options()) != 1 {
		t.Fatalf("blank: %v %v", s, err)
	}
}

func TestCanSwitch(t *testing.T) {
	s, _ := Parse(sample)
	cases := []struct {
		from, to string
		want     bool
	}{
		{"", "highmem", true},
		{"highmem", "standard", true},
		{"standard", "standard", false},
		{"standard", "gpu-l4", false},
		{"gpu-l4", "standard", false},
		{"standard", "nope", false},
	}
	for _, c := range cases {
		if got := s.CanSwitch(c.from, c.to); got != c.want {
			t.Errorf("CanSwitch(%q,%q) = %v", c.from, c.to, got)
		}
	}
}

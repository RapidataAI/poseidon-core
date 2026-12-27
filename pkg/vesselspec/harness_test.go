package vesselspec

import (
	"strings"
	"testing"

	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
)

func TestParseAgentIDs(t *testing.T) {
	for _, tc := range []struct{ in, harness, provider string }{
		{"", "", moduleapi.NativeProvider},
		{" Acme-CLI2 ", "acme-cli2", "acme-cli2"},
		{"\tacme\n", "acme", "acme"},
		{"native", "native", moduleapi.NativeProvider},
	} {
		if got, err := ParseHarness(tc.in); err != nil || string(got) != tc.harness {
			t.Errorf("ParseHarness(%q) = (%q, %v), want %q", tc.in, got, err, tc.harness)
		}
		if got, err := ParseProvider(tc.in); err != nil || string(got) != tc.provider {
			t.Errorf("ParseProvider(%q) = (%q, %v), want %q", tc.in, got, err, tc.provider)
		}
	}
	for _, in := range []string{"acme_cli", "-acme", "acme-", "acme--cli", "2acme", "../acme", "acme cli", strings.Repeat("a", 64)} {
		if _, err := ParseHarness(in); err == nil {
			t.Errorf("ParseHarness(%q) must be an error", in)
		}
		if _, err := ParseProvider(in); err == nil {
			t.Errorf("ParseProvider(%q) must be an error", in)
		}
	}
}

// Every vessel names its harness on the CR.
func TestNewCarriesTheHarness(t *testing.T) {
	d := Defaults{Namespace: "ns", Image: "img"}
	h := poseidonv1alpha1.VesselHarness("acme-cli")
	if v := New(d, Options{Name: "a", Harness: h}); v.Spec.Harness != h {
		t.Errorf("harness %q must be carried, got %q", h, v.Spec.Harness)
	}
}

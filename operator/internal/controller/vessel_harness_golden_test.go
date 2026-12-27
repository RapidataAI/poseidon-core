package controller

import (
	"encoding/json"
	"flag"
	"os"
	"path/filepath"
	"testing"

	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"
	claudeoperator "github.com/RapidataAI/poseidon-core/gateway/modules/claude/operator"
	openrouteroperator "github.com/RapidataAI/poseidon-core/gateway/modules/openrouter/operator"
	"github.com/RapidataAI/poseidon-core/pkg/vesselspec"
)

var updateHarnessGoldens = flag.Bool("update-harness-goldens", false, "rewrite testdata/harness-golden")

// Each installed harness's Vessel CR and agent pod env must stay byte-identical to the goldens.
func TestHarnessGoldens(t *testing.T) {
	for _, name := range []string{claudeoperator.Harness().Name(), openrouteroperator.OpenCode().Name()} {
		t.Run(name, func(t *testing.T) {
			v := vesselspec.New(vesselspec.Defaults{Namespace: "sessions", Image: "org-image:1"}, vesselspec.Options{
				Name:    "ves-golden" + name,
				Harness: poseidonv1alpha1.VesselHarness(name), OwnerID: "00000000-0000-4000-a000-00000000ada0", OwnerEmail: "ada@example.com",
			})
			r := &VesselReconciler{Pod: VesselPodConfig{AgentOTLPEndpoint: "http://agent-collector:4318"}}
			pod := r.buildCliPodFor(v, "")
			got, err := json.MarshalIndent(map[string]any{"spec": v.Spec, "env": pod.Spec.Containers[0].Env}, "", "  ")
			if err != nil {
				t.Fatal(err)
			}
			path := filepath.Join("testdata", "harness-golden", name+".json")
			if *updateHarnessGoldens {
				if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, append(got, '\n'), 0o644); err != nil {
					t.Fatal(err)
				}
				return
			}
			want, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if string(want) != string(got)+"\n" {
				t.Errorf("%s drifted from its golden:\n%s", name, got)
			}
		})
	}
}

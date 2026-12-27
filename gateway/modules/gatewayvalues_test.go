package modules_test

import (
	"os"
	"path/filepath"
	"testing"

	"gopkg.in/yaml.v3"
)

// gatewayCoreKeys are core gateway runtime settings admitted under gateway.* in values.yaml.
// Module settings belong under modules.<id>.*, cross-cutting subsystems at top level (ingress.*, storage.*, vcs.*).
var gatewayCoreKeys = map[string]bool{
	"annotations":         true,
	"authz":               true,
	"defaultHarness":      true,
	"extraEnv":            true,
	"extraInitContainers": true,
	"extraVolumeMounts":   true,
	"extraVolumes":        true,
	"localAuth":           true,
	"oidc":                true,
	"packs":               true,
	"port":                true,
	"publicURL":           true,
	"replicas":            true,
	"resources":           true,
	"sidebar":             true,
	"trustBundle":         true,
}

// TestGatewayValuesAllowlist keeps new module- or cloud-specific keys out of gateway.* in values.yaml.
func TestGatewayValuesAllowlist(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join(repoRoot(t), "helm", "poseidon", "values.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	var values struct {
		Gateway map[string]any `yaml:"gateway"`
	}
	if err := yaml.Unmarshal(raw, &values); err != nil {
		t.Fatal(err)
	}
	compiled := coreTree(t).Manifests(t)
	for k := range values.Gateway {
		if _, isModule := compiled[k]; isModule {
			t.Errorf("helm/poseidon/values.yaml has module key gateway.%s: move it under modules.%s.*", k, k)
			continue
		}
		if !gatewayCoreKeys[k] {
			t.Errorf("helm/poseidon/values.yaml adds gateway.%s: module keys belong under modules.<id>.*, "+
				"subsystems at top level; if truly core gateway runtime, add it to gatewayCoreKeys", k)
		}
	}
	for k := range gatewayCoreKeys {
		if _, ok := values.Gateway[k]; !ok {
			t.Errorf("gatewayCoreKeys lists %q, which is no longer in helm/poseidon/values.yaml: drop it", k)
		}
	}
}

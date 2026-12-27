package moduletree

import (
	"bytes"
	"errors"
	"flag"
	"io/fs"
	"os"
	"path/filepath"
	"testing"

	"sigs.k8s.io/yaml"

	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
)

var updateModuleSettings = flag.Bool("update-module-settings", false,
	"rewrite the tree's ModuleSettings file from its manifests")

const moduleSettingsHeader = "# Generated from each module's Manifest.Settings: the variables core's chart " +
	"renders from modules.<id>. Never edit;\n# run go test with -update-module-settings " +
	"on the test that calls moduletree.Check.\n"

func chartHelpersAreCores(t *testing.T, tr Tree) {
	if tr.ChartHelpers == "" {
		return
	}
	want, err := os.ReadFile(filepath.Join(tr.coreRoot(t), "helm", "poseidon", "templates", "_shared.tpl"))
	if err != nil {
		t.Fatal(err)
	}
	if have, err := os.ReadFile(tr.abs(tr.ChartHelpers)); err != nil || !bytes.Equal(have, want) {
		t.Errorf("%s is not what the pinned core prints: go run %s/hack/gen-module-schema -helpers > it",
			tr.ChartHelpers, coreModule)
	}
}

// moduleSettingsAreGenerated holds the file core's chart and poseidon-build read to the manifests that own it.
func moduleSettingsAreGenerated(t *testing.T, tr Tree) {
	local, settings := tr.inTree(t), map[string]map[string]moduleapi.HelmSetting{}
	for id, m := range tr.Manifests(t) {
		if s := m.HelmSettings(); local[id] && len(s) > 0 {
			settings[id] = s
		}
	}
	if tr.ModuleSettings == "" {
		for id := range settings {
			t.Errorf("module %s names Helm paths, which no chart renders until Tree.ModuleSettings names this source's "+
				"helm/module-settings.yaml", id)
		}
		return
	}
	raw, err := yaml.Marshal(settings)
	if err != nil {
		t.Fatal(err)
	}
	file, want := tr.abs(tr.ModuleSettings), moduleSettingsHeader+string(raw)
	if *updateModuleSettings {
		if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, []byte(want), 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	if have, err := os.ReadFile(file); err != nil && !errors.Is(err, fs.ErrNotExist) {
		t.Fatal(err)
	} else if string(have) != want {
		t.Errorf("%s is stale: run this test with -update-module-settings", tr.ModuleSettings)
	}
}

// Package modules_test enforces the module boundaries and hook-ups of
// docs/design/modules.md on gateway/modules: each failure names the file or line to fix.
package modules_test

import (
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"

	"github.com/RapidataAI/poseidon-core/gateway/modules/all"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi/moduletest"
	"github.com/RapidataAI/poseidon-core/pkg/moduletree"
)

func repoRoot(t *testing.T) string {
	t.Helper()
	root, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(root, "go.mod")); err != nil {
		t.Fatalf("repo root not found from %s: %v", root, err)
	}
	return root
}

func coreTree(t *testing.T) moduletree.Tree {
	return moduletree.Tree{
		Root: repoRoot(t), Dir: "gateway/modules", Modules: all.Compiled(),
		Registry: "gateway/modules/all", Composers: []string{"gateway/cmd", "gateway/server!", "gateway/integrationtest!"},
		OperatorComposers: []string{"operator/all", "operator/internal/controller!"},
		ModuleSettings:    "helm/poseidon/files/module-settings.yaml",
		EnvExample:        ".env.example", Packs: "packs/modules", PlatformOwner: "@LucStr",
		Web: "frontend/src/modules/<id>", WebRegistry: "frontend/vite.config.ts", WebEntry: "./src/modules/<id>",
		PlatformSkillsCalling: map[string]string{"add-mcp-server": "it also covers static MCP servers, which are core"},
	}
}

func TestModuleTree(t *testing.T) { moduletree.Check(t, coreTree(t)) }

// chartKeys are the chart's own keys under modules, which no module id may be.
var chartKeys = []string{"preset", "compiled", "requires", "settings"}

func TestEveryModuleHasAHelmSwitch(t *testing.T) {
	root := repoRoot(t)
	raw, err := os.ReadFile(filepath.Join(root, "helm", "poseidon", "values.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	var values struct {
		Modules map[string]any `yaml:"modules"`
	}
	if err := yaml.Unmarshal(raw, &values); err != nil {
		t.Fatal(err)
	}
	compiled := coreTree(t).Manifests(t)
	for id := range compiled {
		v, ok := values.Modules[id]
		if !ok {
			t.Errorf("helm/poseidon/values.yaml has no modules.%s", id)
			continue
		}
		m, isMap := v.(map[string]any)
		if !isMap {
			t.Errorf("helm/poseidon/values.yaml sets modules.%s to %T, want a map", id, v)
			continue
		}
		enabled, hasEnabled := m["enabled"]
		if id == "transcripts" || id == "dump" {
			if hasEnabled {
				t.Errorf("helm/poseidon/values.yaml sets modules.%s.enabled to %v: leave it unset so modules.preset core turns it on", id, enabled)
			}
		} else if !hasEnabled || enabled != false {
			t.Errorf("helm/poseidon/values.yaml sets modules.%s.enabled to %v: the chart runs no module by default, so it must be false", id, enabled)
		}
	}
	listed, _ := values.Modules["compiled"].([]any)
	var names []string
	for _, id := range listed {
		names = append(names, fmt.Sprint(id))
	}
	if want := slices.Sorted(maps.Keys(compiled)); !slices.Equal(names, want) {
		t.Errorf("helm/poseidon/values.yaml modules.compiled = %v, want core's compiled ids %v", names, want)
	}
	requires := map[string]any{}
	for id, m := range compiled {
		if len(m.Requires) > 0 {
			requires[id] = m.Requires
		}
	}
	if got, want := fmt.Sprint(values.Modules["requires"]), fmt.Sprint(requires); got != want {
		t.Errorf("helm/poseidon/values.yaml modules.requires = %s, want core's manifests' %s", got, want)
	}
	for id := range values.Modules {
		if _, ok := compiled[id]; !ok && !slices.Contains(chartKeys, id) {
			t.Errorf("helm/poseidon/values.yaml switches modules.%s, which no compiled-in module is: a typo would leave the real one off", id)
		}
	}
	raw, err = os.ReadFile(filepath.Join(root, "helm", "poseidon", "values.schema.json"))
	if err != nil {
		t.Fatal(err)
	}
	var schema struct {
		Properties struct {
			Modules struct {
				Properties map[string]any `json:"properties"`
			} `json:"modules"`
		} `json:"properties"`
	}
	if err := json.Unmarshal(raw, &schema); err != nil {
		t.Fatal(err)
	}
	for id := range compiled {
		if _, ok := schema.Properties.Modules.Properties[id]; !ok {
			t.Errorf("helm/poseidon/values.schema.json has no closed modules.%s block", id)
		}
	}
	for id := range schema.Properties.Modules.Properties {
		if _, ok := compiled[id]; !ok && !slices.Contains(chartKeys, id) {
			t.Errorf("helm/poseidon/values.schema.json closes modules.%s, which no compiled-in module is: its own chart owns that block", id)
		}
	}
}

// namedInTemplates are the modules core's templates may name, each with why; any other belongs in its Settings and
// helm/poseidon/files/hooks/<id>.yaml. A new line here is the platform owner's call, in review.
var namedInTemplates = map[string]string{
	"_helpers.tpl dump":                  "its bucket decides which storage backends the gateway mounts",
	"_helpers.tpl transcripts":           "its bucket decides which storage backends the gateway mounts",
	"_helpers.tpl mcp":                   "its OAuth clients' Secrets are ExternalSecrets core renders",
	"_helpers.tpl write-runs":            "its credentials are mounted by the run machinery, which is core",
	"gateway/deployment.yaml write-runs": "run pods need a sessions namespace of their own",
	"gateway/rbac.yaml write-runs":       "the gateway's right to start run pods",
	"sessions/run-pods.yaml write-runs":  "the run pods' policies",
	"gateway/deployment.yaml claude":     "gateway.defaultHarness defaults to it",
	"gateway/deployment.yaml memory":     "the resource, not the module",
	"NOTES.txt *":                        "tells the installer which harness to switch on",
}

func TestTemplatesNameNoModule(t *testing.T) {
	dir := filepath.Join(repoRoot(t), "helm", "poseidon", "templates")
	seen := map[string]bool{}
	err := filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		raw, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(dir, p)
		for id := range coreTree(t).Manifests(t) {
			if !regexp.MustCompile(`"` + id + `"|\bmodules\.` + id + `\b`).Match(raw) {
				continue
			}
			at := rel + " " + id
			if rel == "NOTES.txt" {
				at = rel + " *"
			}
			seen[at] = true
			if namedInTemplates[at] == "" {
				t.Errorf("templates/%s names module %s: render it from its Settings or files/hooks/%s.yaml", rel, id, id)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	for at := range namedInTemplates {
		if !seen[at] {
			t.Errorf("namedInTemplates lists %q, which no template names any more: delete the line", at)
		}
	}
}

// frontend/src/modules/core.ts, which every deployment's dashboard starts from, lists exactly all.Core().
func TestCoreDashboardModulesAreCore(t *testing.T) {
	root := repoRoot(t)
	coreList, err := os.ReadFile(filepath.Join(root, "frontend", "src", "modules", "core.ts"))
	if err != nil {
		t.Fatal(err)
	}
	core := map[string]bool{}
	for _, m := range all.Core() {
		core[m.Manifest().ID] = true
	}
	for id := range coreTree(t).Manifests(t) {
		if _, err := os.Stat(filepath.Join(root, "frontend", "src", "modules", id)); err != nil {
			continue
		}
		if listed := strings.Contains(string(coreList), "from './"+id+"'"); listed != core[id] {
			t.Errorf("frontend/src/modules/core.ts lists %s: %v, but all.Core() has it: %v", id, listed, core[id])
		}
	}
}

// Every agent route a core module registers has exactly one shared-vessel verdict in its manifest.
func TestEveryAgentRouteHasASharedVerdict(t *testing.T) {
	tr := coreTree(t)
	fs := []moduletest.Option{moduletest.WithEnv("POSEIDON_BLOB_BACKEND", "fs"), moduletest.WithEnv("POSEIDON_BLOB_BUCKET", "t"),
		moduletest.WithEnv("POSEIDON_BLOB_FS_ROOT", t.TempDir())}
	tr.SharedOptions = map[string][]moduletest.Option{"transcripts": fs, "dump": fs,
		"mcp": {moduletest.WithEnv("GATEWAY_PUBLIC_URL", "https://poseidon.example")}}
	moduletree.CheckSharedRoutes(t, tr)
}

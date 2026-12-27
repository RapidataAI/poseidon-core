package main

import (
	"errors"
	"fmt"
	"io"
	"log"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/google/go-containerregistry/pkg/name"
	"github.com/google/go-containerregistry/pkg/registry"
	"github.com/google/go-containerregistry/pkg/v1/empty"
	"github.com/google/go-containerregistry/pkg/v1/remote"
)

func validConfig() Config {
	return Config{Core: Core{Version: "v0.1.101", Commit: strings.Repeat("a", 40)}, CoreImages: defaultCoreImages,
		Registry: "ghcr.io/acme/poseidon", Tag: tagHash, Values: "deploy/poseidon.values.yaml",
		Sources: []Source{{Git: "https://github.com/acme/poseidon-weather", Ref: "v1.2.0", Commit: strings.Repeat("b", 40),
			Modules: []string{"weather"}}}}
}

func TestConfigCheck(t *testing.T) {
	for _, tc := range []struct {
		name   string
		mutate func(*Config)
		want   string
	}{
		{"a valid file", func(*Config) {}, ""},
		{"a dependency-only source", func(c *Config) { c.Sources[0].Modules = []string{} }, ""},
		{"core is not a release", func(c *Config) { c.Core.Version = "main" }, "core.version"},
		{"the registry carries a tag", func(c *Config) { c.Registry = "ghcr.io/acme/poseidon:v1" }, "registry:"},
		{"values leave the repository", func(c *Config) { c.Values = "../values.yaml" }, "values:"},
		{"a source over ssh", func(c *Config) { c.Sources[0].Git = "git@github.com:acme/x.git" }, "https://"},
		{"a source URL with credentials", func(c *Config) { c.Sources[0].Git = "https://tok@github.com/acme/x" }, "without credentials"},
		{"a path leaving the repository", func(c *Config) { c.Sources[0].Path = "../other" }, "stay inside"},
		{"no module list", func(c *Config) { c.Sources[0].Modules = nil }, "list the module ids"},
		{"the chart's reserved id", func(c *Config) { c.Sources[0].Modules = []string{"preset"} }, "reserved"},
		{"the chart's compiled list", func(c *Config) { c.Sources[0].Modules = []string{"compiled"} }, "reserved"},
		{"an id selected twice", func(c *Config) {
			c.Sources = append(c.Sources, Source{Git: "https://github.com/acme/b", Ref: "v1", Modules: []string{"weather"}})
		}, "selected twice"},
		{"an unpinned source", func(c *Config) { c.Sources[0].Commit = "abc1234" }, "not pinned"},
		{"an unpinned core", func(c *Config) { c.Core.Commit = "" }, "not pinned"},
		{"a registry name prefix and a mirror", func(c *Config) {
			c.Registry, c.Mirrors = "europe-docker.pkg.dev/p/r/poseidon-", []string{"ghcr.io/acme/poseidon-"}
		}, ""},
		{"a mirror without a path", func(c *Config) { c.Mirrors = []string{"ghcr.io"} }, "mirrors[0]"},
		{"an unknown tag mode", func(c *Config) { c.Tag = "date" }, "neither hash nor release"},
		{"a local source in release mode", func(c *Config) {
			c.Tag, c.Sources = tagRelease, append(c.Sources, Source{Local: ".", Modules: []string{"crm"}})
		}, ""},
		{"a local source in hash mode", func(c *Config) {
			c.Sources = append(c.Sources, Source{Local: ".", Modules: []string{"crm"}})
		}, "needs tag: release"},
		{"a local source leaving the repository", func(c *Config) {
			c.Tag, c.Sources = tagRelease, append(c.Sources, Source{Local: "../other", Modules: []string{"crm"}})
		}, "stay inside"},
		{"a local source with a ref", func(c *Config) {
			c.Tag, c.Sources = tagRelease, append(c.Sources, Source{Local: ".", Ref: "v1", Modules: []string{"crm"}})
		}, "takes no git, ref"},
		{"two local sources", func(c *Config) {
			c.Tag = tagRelease
			c.Sources = append(c.Sources, Source{Local: "a", Modules: []string{"crm"}}, Source{Local: "b", Modules: []string{"drone"}})
		}, "at most one local"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := validConfig()
			tc.mutate(&c)
			err := errors.Join(c.check(), c.checkPinned())
			if tc.want == "" && err != nil || tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)) {
				t.Errorf("check() = %v, want an error naming %q", err, tc.want)
			}
		})
	}
}

func TestBuildTagChangesWithEveryInput(t *testing.T) {
	base := buildTag(validConfig())
	for _, tc := range []struct {
		name   string
		mutate func(*Config)
		same   bool
	}{
		{"the same inputs", func(*Config) {}, true},
		{"one more module id at the same version", func(c *Config) { c.Sources[0].Modules = append(c.Sources[0].Modules, "radar") }, false},
		{"another registry", func(c *Config) { c.Registry = "ghcr.io/other/poseidon" }, false},
		{"a moved source commit", func(c *Config) { c.Sources[0].Commit = strings.Repeat("c", 40) }, false},
		{"another core commit", func(c *Config) { c.Core.Commit = strings.Repeat("d", 40) }, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := validConfig()
			c.Sources = slices.Clone(c.Sources)
			tc.mutate(&c)
			if got := buildTag(c); (got == base) != tc.same {
				t.Errorf("tag %s vs %s, want same=%v", got, base, tc.same)
			}
		})
	}
}

func TestCheckOrgImage(t *testing.T) {
	for _, tc := range []struct{ name, dockerfile, want string }{
		{"the build's core release", "ARG OS_IMAGE=ghcr.io/acme/poseidon-core-os:v0.1.101\nFROM ${OS_IMAGE}\n", ""},
		{"another release", "FROM ghcr.io/acme/poseidon-core-os:v0.1.68\n", "builds on poseidon-os v0.1.68"},
		{"no poseidon-os base", "FROM debian:bookworm\n", "names no poseidon-os"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := filepath.Join(t.TempDir(), "Dockerfile")
			if err := os.WriteFile(f, []byte(tc.dockerfile), 0o644); err != nil {
				t.Fatal(err)
			}
			err := checkOrgImage(f, "v0.1.101")
			if tc.want == "" && err != nil || tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)) {
				t.Errorf("checkOrgImage() = %v, want an error naming %q", err, tc.want)
			}
		})
	}
}

func TestCheckProbe(t *testing.T) {
	vessel := &[]exposure{}
	sel := func(id string, image, operator bool) selected {
		return selected{ID: id, Image: image, Operator: operator}
	}
	for _, tc := range []struct {
		name string
		mod  probeModule
		sel  selected
		r    probeReport
		want string
	}{
		{"a module with an image and a harness", probeModule{ID: "x", Vessel: vessel, Harnesses: []string{"x-cli"}},
			sel("x", true, true), probeReport{Adapters: map[string]string{"x": "x-cli"}}, ""},
		{"Manifest.ID differs from the directory", probeModule{ID: "y"}, sel("x", false, false), probeReport{}, "must agree"},
		{"a vessel part with neither an image nor packs", probeModule{ID: "x", Vessel: vessel}, sel("x", false, false), probeReport{}, "neither image/Dockerfile"},
		{"a vessel part that is only packs", probeModule{ID: "x", Vessel: vessel}, selected{ID: "x", Packs: true}, probeReport{}, ""},
		{"an image without a vessel part", probeModule{ID: "x"}, sel("x", true, false), probeReport{}, "declares no vessel part"},
		{"a harness without an adapter", probeModule{ID: "x", Harnesses: []string{"x-cli"}}, sel("x", false, false), probeReport{}, "no operator/"},
		{"an adapter driving another harness", probeModule{ID: "x", Harnesses: []string{"x-cli"}},
			sel("x", false, true), probeReport{Adapters: map[string]string{"x": "y-cli"}}, "drives"},
		{"a set the gateway refuses", probeModule{ID: "x"}, sel("x", false, false), probeReport{Check: "overlapping route"}, "gateway would refuse"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tc.r.Modules = append(tc.r.Modules, tc.mod)
			tc.r.Selected = []string{tc.mod.ID}
			err := checkProbe(tc.r, []selected{tc.sel})
			if tc.want == "" && err != nil || tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)) {
				t.Errorf("checkProbe() = %v, want an error naming %q", err, tc.want)
			}
		})
	}
}

func TestDashboardOrder(t *testing.T) {
	core := []string{"claude", "dump", "github"}
	for _, tc := range []struct {
		name   string
		ours   []string
		orders [][]string
		after  [][2]string
		want   []string // nil: refused
	}{
		{"no source order: core, then the selected", []string{"alpha"}, nil, nil, []string{"claude", "dump", "github", "alpha"}},
		{"a source order interleaves core's", []string{"alpha", "beta"}, [][]string{{"claude", "alpha", "github", "unknown", "beta"}}, nil,
			[]string{"claude", "alpha", "github", "beta", "dump"}},
		{"AFTER places each id after its anchor, in order, chains included", []string{"alpha", "beta"}, nil,
			[][2]string{{"alpha", "claude"}, {"beta", "alpha"}}, []string{"claude", "alpha", "beta", "dump", "github"}},
		{"an AFTER anchor not compiled in", []string{"alpha"}, nil, [][2]string{{"alpha", "papers"}}, nil},
		{"an AFTER id not compiled in is skipped", []string{"alpha"}, nil, [][2]string{{"papers", "claude"}},
			[]string{"claude", "dump", "github", "alpha"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := dashboardOrder(core, tc.ours, tc.orders, tc.after)
			if (err != nil) != (tc.want == nil) || !slices.Equal(got, tc.want) {
				t.Errorf("dashboardOrder() = %v, %v, want %v", got, err, tc.want)
			}
		})
	}
}

func TestGoContextBinaries(t *testing.T) {
	for _, tc := range []struct {
		name, dockerfile string
		want             [][2]string
		err              bool
	}{
		{"plain copies, deduplicated", "FROM scratch AS go\nCOPY --from=go /libexec/render /m/\nCOPY --from=go /libexec/render /n/\nCOPY --from=go /bin/app /bin/\n",
			[][2]string{{"libexec", "render"}, {"bin", "app"}}, false},
		{"a nested path is refused", "COPY --from=go /a/b/c /x\n", nil, true},
		{"an option-looking name is refused", "COPY --from=go /bin/-x /x\n", nil, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := filepath.Join(t.TempDir(), "Dockerfile")
			if err := os.WriteFile(f, []byte(tc.dockerfile), 0o644); err != nil {
				t.Fatal(err)
			}
			got, err := goContextBinaries(f)
			if (err != nil) != tc.err || !slices.Equal(got, tc.want) {
				t.Errorf("goContextBinaries() = %v, %v; want %v, error %v", got, err, tc.want, tc.err)
			}
		})
	}
}

func TestCheckEnabled(t *testing.T) {
	r := probeReport{Modules: []probeModule{{ID: "dump"}, {ID: "transcripts"}, {ID: "beta", Requires: []string{"openrouter"}}, {ID: "openrouter"},
		{ID: "notes", Requires: []string{"dump"}}}}
	for _, tc := range []struct {
		name, values, want string
	}{
		{"the preset satisfies a requirement", "modules:\n  preset: core\n  notes: {enabled: true}\n", ""},
		{"an id no source compiles in", "modules:\n  weather: {enabled: true}\n", "no source compiles in"},
		{"a required module left off", "modules:\n  beta: {enabled: true}\n", "requires openrouter"},
		{"a switched-off module is not checked", "modules:\n  weather: {enabled: false}\n", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := filepath.Join(t.TempDir(), "values.yaml")
			if err := os.WriteFile(f, []byte(tc.values), 0o644); err != nil {
				t.Fatal(err)
			}
			err := checkEnabled(f, r, map[string][]string{"core": {"dump", "transcripts"}})
			if tc.want == "" && err != nil || tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)) {
				t.Errorf("checkEnabled() = %v, want an error naming %q", err, tc.want)
			}
		})
	}
}

// The generated gateway, operator and probe compile against this core, so an API they call cannot move unnoticed.
func TestGeneratedProgramsCompileAgainstCore(t *testing.T) {
	if testing.Short() {
		t.Skip("builds the gateway")
	}
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	core, err := readGoModule(root)
	if err != nil {
		t.Fatal(err)
	}
	core.Version = "v0.0.0"
	gen := t.TempDir()
	if err := writeGenerated(gen, genInput{Core: core, Tools: []string{core.Path + "/cmd/poseidon-init"}}); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"mod", "tidy"}, {"vet", "./..."}} {
		if _, err := goCmd(gen, nil, args...); err != nil {
			t.Fatal(err)
		}
	}
	out, err := goCmd(gen, nil, "run", "./probe")
	if err != nil {
		t.Fatal(err)
	}
	r, err := parseProbe(out)
	if err != nil || r.Check != "" || r.Install != "" || len(r.Modules) == 0 {
		t.Fatalf("core alone probes as %+v (%v)", r, err)
	}
}

func TestGenerateControllerWithoutHarness(t *testing.T) {
	dir := t.TempDir()
	root := filepath.Join(dir, "modules", "weather")
	core, err := readGoModule("../..")
	if err != nil {
		t.Fatal(err)
	}
	core.Dir, err = filepath.Abs(core.Dir)
	if err != nil {
		t.Fatal(err)
	}
	for part, body := range map[string]string{
		"": `import "` + core.Path + `/pkg/moduleapi"
func New() moduleapi.Module { panic("compile only") }`,
		"controllers": `import ctrl "sigs.k8s.io/controller-runtime"
func Setup(ctrl.Manager) error { return nil }`,
		"api/v1alpha1": `import "k8s.io/apimachinery/pkg/runtime"
func AddToScheme(*runtime.Scheme) error { return nil }`,
	} {
		dir := filepath.Join(root, part)
		if err := os.MkdirAll(dir, 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "module.go"), []byte("package weather\n"+body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	src := goModule{Dir: dir, Path: "example.org/source", Version: "v0.0.0"}
	if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module "+src.Path+"\ngo "+core.GoLine+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	sel, err := findSelected(src, []string{"weather"}, new(int))
	if err != nil {
		t.Fatal(err)
	}
	var out strings.Builder
	mixed := append(sel, selected{Alias: "m1", Pkg: "example.org/source/modules/forecast", KubeTypes: true},
		selected{Alias: "m2", Pkg: "example.org/source/modules/alerts", Controllers: true})
	if err := operatorTmpl.Execute(&out, genInput{Selected: mixed}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), `m0controllers "example.org/source/modules/weather/controllers"`) ||
		strings.Count(out.String(), "append(opts.Controllers, m0controllers.Setup)") != 1 ||
		strings.Count(out.String(), "append(opts.KubeTypes, m0api.AddToScheme)") != 1 ||
		strings.Contains(out.String(), "m1") || strings.Contains(out.String(), "m2api") ||
		strings.Count(out.String(), "append(opts.Controllers, m2controllers.Setup)") != 1 ||
		strings.Contains(out.String(), "opts.Harnesses") {
		t.Fatal(out.String())
	}
	out.Reset()
	if err := gatewayTmpl.Execute(&out, genInput{Selected: sel}); err != nil {
		t.Fatal(err)
	}
	if strings.Count(out.String(), "append(opts.KubeTypes, m0api.AddToScheme)") != 1 {
		t.Fatal(out.String())
	}
	if testing.Short() {
		return
	}
	gen := t.TempDir()
	if err := writeGenerated(gen, genInput{Core: core, Sources: []goModule{src}, Selected: sel}); err != nil {
		t.Fatal(err)
	}
	if _, err := goCmd(gen, nil, "build", "./gateway", "./operator", "./probe"); err != nil {
		t.Fatal(err)
	}
}

// TestStageWorkspace: core's frontend and each source become one npm workspace whose packages resolve each
// other, keep their own trees (a module's ../../../pkg/<x>/web import) and depend on nothing but the registry.
func TestStageWorkspace(t *testing.T) {
	if _, err := exec.LookPath("npm"); err != nil {
		t.Skip("npm is not on PATH")
	}
	write := func(t *testing.T, path, body string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	const files = `"files": ["index.ts", "modules/*/web/**", "pkg/*/web/**"]`
	for _, tc := range []struct {
		name string
		deps string // the source's dependencies
		want string // "" stages
	}{
		{"a registry range and an alias of core at its release", `{"react": "^19.2.0", "@poseidon/dashboard": "npm:@acme/dashboard@0.1.101"}`, ""},
		{"an alias of core at another release", `{"@poseidon/dashboard": "npm:@acme/dashboard@0.1.99"}`, "compiles in 0.1.101"},
		{"a git dependency", `{"left-pad": "github:acme/left-pad"}`, "only on registry versions"},
		{"a tarball URL", `{"left-pad": "https://example.org/left-pad.tgz"}`, "only on registry versions"},
		{"a dist-tag", `{"left-pad": "latest"}`, "only on registry versions"},
		{"a dist-tag with a digit", `{"left-pad": "beta2"}`, "only on registry versions"},
		{"a range union and a hyphen range", `{"left-pad": "^1.2.0 || 2.x", "right-pad": "1.0.0 - 1.4.0", "@poseidon/dashboard": "*"}`, ""},
		{"an = pin of core at another release", `{"@poseidon/dashboard": "=0.1.99+build"}`, "compiles in 0.1.101"},
		{"a spaced = pin of core at another release", `{"@poseidon/dashboard": "= 0.1.99"}`, "compiles in 0.1.101"},
		{"an alias of core by range", `{"@poseidon/dashboard": "npm:@acme/dashboard@^0.1.0"}`, "compiles in 0.1.101"},
		{"a canary tag", `{"left-pad": "1-canary"}`, "only on registry versions"},
		{"an alias of core under another name", `{"ui": "npm:@poseidon/dashboard@0.1.101"}`, "under its own name"},
		{"a spaced comparator range", `{"left-pad": ">= 1.0.0 < 2", "@poseidon/dashboard": "*"}`, ""},
		{"a pin of core at another release", `{"@poseidon/dashboard": "0.1.99"}`, "compiles in 0.1.101"},
		{"a package in core's scope that is no workspace package", `{"@poseidon/evil": "^1.0.0"}`, "no workspace package"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			w := workdir(filepath.Join(root, "work"))
			write(t, filepath.Join(w.core(), "frontend", "package.json"),
				`{"name": "@poseidon/dashboard", "version": "0.0.0", "dependencies": {"katex": "^0.19.0"},
				"devDependencies": {"vite": "^8.0.0"}, "overrides": {"rehype-katex": {"katex": "$katex"}}}`)
			write(t, filepath.Join(w.core(), "frontend", "node_modules", "junk"), "x")
			src := filepath.Join(root, "extras")
			write(t, filepath.Join(src, "package.json"), `{"name": "@poseidon/extras", "version": "0.0.0", `+files+
				`, "dependencies": `+tc.deps+`, "devDependencies": {"left-pad": "file:../x"}, "scripts": {"prepack": "exit 1"}}`)
			write(t, filepath.Join(src, "modules", "papers", "web", "index.tsx"), "import '../../../pkg/livedoc/web/provider'\n")
			write(t, filepath.Join(src, "pkg", "livedoc", "web", "provider.ts"), "export {}\n")
			write(t, filepath.Join(src, "pkg", "livedoc", "livedoc.go"), "package livedoc\n")
			c := validConfig()
			c.Sources[0].Ref = "v0.2.0"
			ws, err := stageWorkspace(w, c, []goModule{{Path: "example.org/extras", Dir: src}})
			if tc.want != "" {
				if err == nil || !strings.Contains(err.Error(), tc.want) {
					t.Fatalf("stageWorkspace() = %v, want an error containing %q", err, tc.want)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			for _, f := range []string{"src-0/modules/papers/web/index.tsx", "src-0/pkg/livedoc/web/provider.ts"} {
				if !fileExists(filepath.Join(ws.dir, f)) {
					t.Errorf("%s was not staged", f)
				}
			}
			for _, f := range []string{"src-0/pkg/livedoc/livedoc.go", "dashboard/node_modules/junk"} {
				if fileExists(filepath.Join(ws.dir, f)) {
					t.Errorf("%s was staged", f)
				}
			}
			rootPkg, _ := readManifest(filepath.Join(ws.dir, "package.json"))
			extras, _ := readManifest(filepath.Join(ws.dir, "src-0", "package.json"))
			dash, _ := readManifest(filepath.Join(ws.dir, "dashboard", "package.json"))
			deps, _ := extras["dependencies"].(map[string]any)
			override, _ := rootPkg["overrides"].(map[string]any)["rehype-katex"].(map[string]any)
			switch {
			case extras["version"] != "0.2.0" || dash["version"] != "0.1.101":
				t.Errorf("versions = %v, %v; want the source's ref and core's release", extras["version"], dash["version"])
			case deps["@poseidon/dashboard"] != "0.1.101":
				t.Errorf("the alias of core = %v, want the workspace package's version", deps["@poseidon/dashboard"])
			case extras["devDependencies"] != nil || extras["scripts"] != nil || dash["devDependencies"] == nil:
				t.Errorf("a source kept devDependencies or scripts, or core lost its toolchain")
			case override["katex"] != "^0.19.0" || dash["overrides"] != nil:
				t.Errorf("overrides = %v, want core's moved to the root with $katex resolved", rootPkg["overrides"])
			case !slices.Equal(ws.members(), []string{"dashboard", "src-0"}):
				t.Errorf("members = %v", ws.members())
			}
		})
	}
}

func TestCheckLock(t *testing.T) {
	for _, tc := range []struct {
		name, pkg, want string
	}{
		{"a registry package with an integrity", `"node_modules/react": {"resolved": "https://registry.npmjs.org/react/-/react-19.2.0.tgz", "integrity": "sha512-x"}`, ""},
		{"a workspace link", `"node_modules/@poseidon/extras": {"resolved": "src-0", "link": true}`, ""},
		{"another package's tarball", `"node_modules/react": {"resolved": "https://registry.npmjs.org/evil/-/evil-1.0.0.tgz", "integrity": "sha512-x"}`,
			"another package's tarball"},
		{"an alias resolving its target", `"node_modules/ui": {"name": "react", "resolved": "https://registry.npmjs.org/react/-/react-19.2.0.tgz", "integrity": "sha512-x"}`, ""},
		{"a dependency bundled in its parent", `"node_modules/a/node_modules/tslib": {"version": "2.8.1", "inBundle": true}`, ""},
		{"another registry", `"node_modules/react": {"resolved": "https://npm.example.org/react.tgz", "integrity": "sha512-x"}`, "only https://registry.npmjs.org/"},
		{"no integrity", `"node_modules/react": {"resolved": "https://registry.npmjs.org/react/-/react-19.2.0.tgz"}`, "only https://registry.npmjs.org/"},
		{"a link out of the workspace", `"node_modules/evil": {"resolved": "../../etc", "link": true}`, "no workspace member"},
		{"a workspace name from the registry", `"node_modules/@poseidon/extras": {"resolved": "https://registry.npmjs.org/@poseidon/extras/-/x.tgz", "integrity": "sha512-x"}`,
			"belongs to the workspace"},
		{"another package of a workspace scope from the registry", `"node_modules/@poseidon/evil": {"resolved": "https://registry.npmjs.org/@poseidon/evil/-/x.tgz", "integrity": "sha512-x"}`,
			"belongs to the workspace"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := checkLock([]byte(`{"packages": {"": {}, "dashboard": {}, `+tc.pkg+`}}`), []string{"dashboard", "src-0"},
				[]string{"@poseidon/dashboard", "@poseidon/extras"})
			if tc.want == "" && err != nil || tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)) {
				t.Errorf("checkLock() = %v, want an error naming %q", err, tc.want)
			}
		})
	}
}

// A local source's compose.Gateway runs in the probe exactly as in the gateway, which may only replace modules.
func TestComposeRunsInTheProbe(t *testing.T) {
	if testing.Short() {
		t.Skip("builds the probe")
	}
	core, err := readGoModule("../..")
	if err != nil {
		t.Fatal(err)
	}
	if core.Dir, err = filepath.Abs(core.Dir); err != nil {
		t.Fatal(err)
	}
	core.Version = "v0.0.0"
	for _, tc := range []struct {
		name, body, want string
	}{
		{"a compose that replaces a module under its id", `o.Modules = all.Swap(o.Modules, o.Modules[0])`, ""},
		{"a compose that drops a module", `o.Modules = o.Modules[1:]`, "changed the module set"},
		{"a compose that serves its own dashboard", `o.Web = fstest.MapFS{}`, "Options.Web"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			src := goModule{Dir: dir, Path: "example.org/deploy", Version: "v0.0.0"}
			files := map[string]string{
				"go.mod": "module " + src.Path + "\ngo " + core.GoLine + "\n",
				"compose/compose.go": `package compose

import (
	"testing/fstest"

	"` + core.Path + `/gateway/modules/all"
	"` + core.Path + `/gateway/server"
)

var _ = fstest.MapFS{}
var _ = all.Swap

func Gateway(o *server.Options) { ` + tc.body + ` }
`,
			}
			for file, body := range files {
				write(t, filepath.Join(dir, file), body)
			}
			gen := t.TempDir()
			g := genInput{Core: core, Sources: []goModule{src}, Tools: []string{core.Path + "/cmd/poseidon-init"},
				Compose: src.Path + "/compose"}
			if err := writeGenerated(gen, g); err != nil {
				t.Fatal(err)
			}
			if _, err := goCmd(gen, nil, "mod", "tidy"); err != nil {
				t.Fatal(err)
			}
			if _, err := goCmd(gen, nil, "vet", "./gateway"); err != nil {
				t.Fatal(err)
			}
			out, err := goCmd(gen, nil, "run", "./probe")
			if err != nil {
				t.Fatal(err)
			}
			r, err := parseProbe(out)
			if err != nil {
				t.Fatal(err)
			}
			if tc.want == "" && r.Check != "" || tc.want != "" && !strings.Contains(r.Check, tc.want) {
				t.Errorf("probe check = %q, want %q", r.Check, tc.want)
			}
		})
	}
}

// adopt-values takes build's values only when they name this build's images and carry exactly the sources'
// hooks.yaml and sidebar rules, read again from the sources.
func TestAdoptValues(t *testing.T) {
	root := t.TempDir()
	for file, body := range map[string]string{
		"modules/crm/hooks.yaml": "env: [{name: A, value: \"1\"}]\n",
		"sidebar/org.rules":      "# org\n",
		"helm/module-settings.yaml": "crm: {A_TOKEN: {kind: string, secretRef: {name: secretName, key: token}}}\n" +
			"off: {B: {kind: string, path: b}}\n",
		"helm/core-keys.yaml": "- gateway.port\n- gateway.replicas\n- global.clusterDomain\n- vessel.dind\n- vessel.dind.mode\n",
	} {
		write(t, filepath.Join(root, file), body)
	}
	c := validConfig()
	c.Tag, c.Registry, c.root = tagRelease, "europe-docker.pkg.dev/p/r/poseidon-", root
	c.Sources = []Source{{Local: ".", Modules: []string{"crm"}, dir: root}}
	w := workdir(filepath.Join(root, ".work"))
	coreValues, err := os.ReadFile(filepath.Join("..", "..", "helm", "poseidon", "values.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(w.core(), "helm", "poseidon"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(w.core(), "helm", "poseidon", "values.yaml"), coreValues, 0o644); err != nil {
		t.Fatal(err)
	}
	coreSettings, err := os.ReadFile(filepath.Join("..", "..", "helm", "poseidon", "files", "module-settings.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(w.core(), "helm", "poseidon", "files", "module-settings.yaml"), string(coreSettings))
	facts, err := readDeployFacts(c, w)
	if err != nil {
		t.Fatal(err)
	}
	report := probeReport{Modules: []probeModule{{ID: "crm", Requires: []string{"claude"}}}}
	declared := map[string]any{"A_TOKEN": map[string]any{"kind": "string", "secretRef": map[string]any{"name": "secretName", "key": "token"}}}
	for _, tc := range []struct {
		name, want string
		module     probeModule
	}{
		{"a source's file and manifest that agree", "", probeModule{ID: "crm", Settings: declared}},
		{"a file its manifest does not declare", "crm: its Manifest.Settings", probeModule{ID: "crm"}},
		{"a replaced core module with other settings", "dump: its Manifest.Settings", probeModule{ID: "dump", Core: true, Settings: declared}},
	} {
		err := checkModuleSettings(w, probeReport{Modules: []probeModule{tc.module}}, facts)
		if (err == nil) != (tc.want == "") || err != nil && !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: %v, want %q", tc.name, err, tc.want)
		}
	}
	good := string(renderValues(c, "", Images{}, report, facts))
	for _, tc := range []struct{ key, want string }{
		{"images.gateway.tag", "the build writes images.gateway"}, {"images", "the build writes images.gateway"},
		{"modules.crm", "the build writes modules"}, {"images.vessel", ""}, {"images.pullSecrets", ""},
	} {
		other := t.TempDir()
		write(t, filepath.Join(other, "helm", "core-keys.yaml"), "- "+tc.key+"\n")
		if _, err := readCoreKeys(other); (err == nil) != (tc.want == "") || err != nil && !strings.Contains(err.Error(), tc.want) {
			t.Errorf("a source reading %s: %v, want %q", tc.key, err, tc.want)
		}
	}
	for _, tc := range []struct {
		name, values, want string
	}{
		{"what build rendered", good, ""},
		{"another hooks.yaml", strings.Replace(good, `value: "1"`, `value: "2"`, 1), "not that module's hooks.yaml"},
		{"another Secret key", strings.Replace(good, "key: token", "key: other", 1), "modules.settings is not"},
		{"no settings", strings.Replace(good, "  settings:\n", "  crm-x:\n", 1), "modules.settings is not"},
		{"settings under a merge key, which Helm reads otherwise", strings.Replace(good, "  settings:\n", "  <<: {settings: {crm: {}}}\n  settings:\n", 1),
			"not written as build writes it"},
		{"another org layer", strings.Replace(good, "# org", "# evil", 1), "sidebar/org.rules"},
		{"another registry", strings.ReplaceAll(good, "europe-docker.pkg.dev/p/r/poseidon-", "evil.example/poseidon-"), "does not make"},
		{"a tag in release mode", strings.Replace(good, "repository: europe-docker.pkg.dev/p/r/poseidon-gateway",
			"repository: europe-docker.pkg.dev/p/r/poseidon-gateway\n    tag: x", 1), "does not make"},
		{"a module poseidon.yaml does not select", strings.Replace(good, "\nmodules:\n", "\nmodules:\n  other:\n    hooksTemplate: \"env: []\"\n", 1), "does not select"},
		{"another compiled list", strings.Replace(good, "    - crm\n", "    - crm\n    - other\n", 1), "modules.compiled"},
		{"a requirement of a module poseidon.yaml does not select", strings.Replace(good, "    crm:\n      - claude\n", "    other:\n      - claude\n", 1),
			"modules.requires names other"},
		{"no requirements", strings.Replace(good, "  requires:\n", "  requirez:\n", 1), "lacks modules.requires"},
		{"a core key off core's default", strings.Replace(good, "replicas: 2", "replicas: 3", 1), "gateway.replicas is not core's chart default"},
		{"a core key of another type", strings.Replace(good, "port: 8080", `port: "8080"`, 1), "gateway.port is not core's chart default"},
		{"a core key dropped", strings.Replace(good, "  clusterDomain: cluster.local\n", "", 1), "global.clusterDomain"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cand := filepath.Join(t.TempDir(), "candidate.yaml")
			if err := os.WriteFile(cand, []byte(tc.values), 0o644); err != nil {
				t.Fatal(err)
			}
			err := adoptValues(c, w, cand, filepath.Join(t.TempDir(), "values.yaml"))
			if tc.want == "" && err != nil || tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)) {
				t.Errorf("adoptValues() = %v, want an error naming %q", err, tc.want)
			}
		})
	}
}

// publish refuses a gateway binary build's untrusted images.json could plant over another file of the image.
func TestCheckBins(t *testing.T) {
	c := validConfig()
	c.Sources[0].Modules = []string{"weather", "poseidon"}
	for _, tc := range []struct {
		name string
		bins []GatewayBin
		want string
	}{
		{"a selected module's binary", []GatewayBin{{"weather", "init"}}, ""},
		{"a module poseidon.yaml does not select", []GatewayBin{{"radar", "init"}}, "does not select"},
		{"a name that leaves the root", []GatewayBin{{"weather", "../x"}}, "names gateway binary"},
		{"the gateway itself", []GatewayBin{{"poseidon", "gateway"}}, "collides"},
		{"one destination twice", []GatewayBin{{"weather", "init"}, {"weather", "init"}}, "collides"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := Images{GatewayBins: tc.bins}.checkBins(c)
			if tc.want == "" && err != nil || tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)) {
				t.Errorf("checkBins() = %v, want an error naming %q", err, tc.want)
			}
		})
	}
}

// A local module image builds from its two trees as committed: an ignored or untracked file stays out.
func TestStageLocalContext(t *testing.T) {
	root := t.TempDir()
	git := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = root
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	files := map[string]string{
		"modules/crm/image/Dockerfile": "FROM scratch\n", "packs/modules/crm/skills/a.md": "a\n",
		"modules/other/x.go": "package other\n", ".gitignore": "secret\n",
	}
	for file, body := range files {
		write(t, filepath.Join(root, file), body)
	}
	git("init", "-q")
	git("add", "-A")
	git("-c", "user.email=a@b", "-c", "user.name=a", "commit", "-qm", "x")
	if err := os.WriteFile(filepath.Join(root, "modules", "crm", "secret"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	ctx, err := stageLocalContext(workdir(t.TempDir()), root, "crm")
	if err != nil {
		t.Fatal(err)
	}
	for f, want := range map[string]bool{"modules/crm/image/Dockerfile": true, "packs/modules/crm/skills/a.md": true,
		"modules/crm/secret": false, "modules/other/x.go": false} {
		if got := fileExists(filepath.Join(ctx, f)); got != want {
			t.Errorf("%s staged: %t, want %t", f, got, want)
		}
	}
}

// Images publish side by side and the gateway last, so a release whose gateway exists is complete.
func TestTheGatewayPublishesLast(t *testing.T) {
	for _, tc := range []struct {
		name, fails string
		want        int // images listed as reconciled
	}{
		{"every image lands", "", 13},
		{"another image fails", "module-m3", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(registry.New(registry.Logger(log.New(io.Discard, "", 0))))
			defer srv.Close()
			host := strings.TrimPrefix(srv.URL, "http://")
			c := Config{Registry: host + "/p", Mirrors: []string{host + "/mirror-"}}
			gatewayLast := true
			var pushed atomic.Int32
			var targets []target
			for i := range 13 {
				id := fmt.Sprintf("module-m%d", i)
				if i == 12 {
					id = imageGateway
				}
				targets = append(targets, target{name: id, build: func() (remote.Taggable, error) {
					if id == tc.fails {
						return nil, errors.New("no")
					}
					if id == imageGateway {
						gatewayLast = pushed.Load() == 12
					}
					pushed.Add(1)
					return empty.Image, nil
				}})
			}
			refs, err := reconcileAll(c, "v1", targets, nil)
			if (err != nil) != (tc.fails != "") || len(refs) != tc.want || !gatewayLast {
				t.Fatalf("reconcileAll = %d images, %v; the gateway came last: %v", len(refs), err, gatewayLast)
			}
			for _, repo := range []string{"/p/", "/mirror-"} {
				ref, _ := name.NewTag(host + repo + imageGateway + ":v1")
				if have, err := exists(ref, nil); err != nil || (have != nil) != (tc.fails == "") {
					t.Errorf("%s exists: %v, %v", ref, have != nil, err)
				}
			}
			if len(refs) > 0 && (!strings.Contains(refs[3], "module-m3:") || !strings.Contains(refs[12], imageGateway+":")) {
				t.Errorf("refs are out of target order: %v", refs)
			}
		})
	}
	if _, err := reconcileAll(Config{Registry: "x/y"}, "v1", []target{{name: "a"}, {name: "a"}}, nil); err == nil {
		t.Error("two targets of one name raced on its tag")
	}
}

package main

import (
	"bytes"
	"errors"
	"fmt"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"text/template"

	"golang.org/x/mod/modfile"
)

// goModule is one Go module the generated programs require: core or a source, replaced by its clone.
type goModule struct {
	Path     string // module path from its go.mod
	Dir      string // its clone, the directory holding go.mod
	Version  string // the version required; replaced, so only its shape matters
	Requires map[string]string
	GoLine   string
}

func readGoModule(dir string) (goModule, error) {
	raw, err := os.ReadFile(filepath.Join(dir, "go.mod"))
	if err != nil {
		return goModule{}, err
	}
	f, err := modfile.ParseLax("go.mod", raw, nil)
	if err != nil || f.Module == nil {
		return goModule{}, fmt.Errorf("%s/go.mod: %v", dir, err)
	}
	m := goModule{Path: f.Module.Mod.Path, Dir: dir, Version: "v0.0.0", Requires: map[string]string{}}
	if f.Go != nil {
		m.GoLine = f.Go.Version
	}
	for _, r := range f.Require {
		m.Requires[r.Mod.Path] = r.Mod.Version
	}
	return m, nil
}

// selected is one module a source compiles in, with what its directory holds.
type selected struct {
	ID          string
	Pkg         string // Go import path of modules/<id>
	Dir         string // modules/<id> in the clone
	Web         bool
	Image       bool
	Packs       bool // packs/modules/<id> at the module root: skills and rules with no image of their own
	Operator    bool
	Controllers bool
	KubeTypes   bool
	Bins        []string // bin/<name>: binaries built into the gateway image as /<id>-<name>
	Alias       string
}

// findSelected locates each selected id's package and parts under <module root>/modules/<id>.
func findSelected(src goModule, ids []string, n *int) ([]selected, error) {
	var out []selected
	for _, id := range ids {
		dir := filepath.Join(src.Dir, "modules", id)
		if !hasGoFiles(dir) {
			return nil, fmt.Errorf("%s has no Go package modules/%s", src.Path, id)
		}
		s := selected{ID: id, Pkg: src.Path + "/modules/" + id, Dir: dir, Alias: fmt.Sprintf("m%d", *n),
			Web:         fileExists(filepath.Join(dir, "web", "index.tsx")),
			Image:       fileExists(filepath.Join(dir, "image", "Dockerfile")),
			Packs:       dirExists(filepath.Join(src.Dir, "packs", "modules", id)),
			Controllers: hasGoFiles(filepath.Join(dir, "controllers")),
			KubeTypes:   hasGoFiles(filepath.Join(dir, "api", "v1alpha1")),
			Operator:    hasGoFiles(filepath.Join(dir, "operator"))}
		bins, err := os.ReadDir(filepath.Join(dir, "bin"))
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return nil, err
		}
		for _, b := range bins {
			if b.IsDir() && hasGoFiles(filepath.Join(dir, "bin", b.Name())) {
				if !plainName.MatchString(b.Name()) {
					return nil, fmt.Errorf("%s: bin/%s is not a plain name", id, b.Name())
				}
				if !isMainPackage(filepath.Join(dir, "bin", b.Name())) {
					return nil, fmt.Errorf("%s: bin/%s is not package main", id, b.Name())
				}
				s.Bins = append(s.Bins, b.Name())
			}
		}
		*n++
		out = append(out, s)
	}
	return out, nil
}

// isMainPackage reports whether every non-test Go file of dir declares package main.
func isMainPackage(dir string) bool {
	files, _ := filepath.Glob(filepath.Join(dir, "*.go"))
	found := false
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		pkg, err := parser.ParseFile(token.NewFileSet(), f, nil, parser.PackageClauseOnly)
		if err != nil || pkg.Name.Name != "main" {
			return false
		}
		found = true
	}
	return found
}

func hasGoFiles(dir string) bool {
	m, _ := filepath.Glob(filepath.Join(dir, "*.go"))
	return slices.ContainsFunc(m, func(f string) bool { return !strings.HasSuffix(f, "_test.go") })
}

func fileExists(p string) bool {
	st, err := os.Stat(p)
	return err == nil && !st.IsDir()
}

// genInput is what the generated programs are written from.
type genInput struct {
	Core     goModule
	Sources  []goModule
	Selected []selected
	Tools    []string // packages the module images copy from the go context, so go mod tidy keeps their deps
	// Compose is the local source's compose package, whose Gateway(*server.Options) the gateway and probe call.
	Compose string
}

func (g genInput) Operators() []selected {
	var out []selected
	for _, s := range g.Selected {
		if s.Operator {
			out = append(out, s)
		}
	}
	return out
}

// writeGenerated writes the generated Go module: the gateway, the operator, the probe and tools.go.
func writeGenerated(dir string, g genInput) error {
	files := map[string]*template.Template{
		"go.mod":           goModTmpl,
		"gateway/main.go":  gatewayTmpl,
		"probe/main.go":    probeTmpl,
		"operator/main.go": operatorTmpl,
		"tools.go":         toolsTmpl,
	}
	for name, t := range files {
		var b bytes.Buffer
		if err := t.Execute(&b, g); err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
		p := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(p, b.Bytes(), 0o644); err != nil {
			return err
		}
	}
	return nil
}

const genHeader = "// Code generated by poseidon-build from poseidon.yaml. DO NOT EDIT.\n\n"

var goModTmpl = template.Must(template.New("go.mod").Parse(`// Generated by poseidon-build. DO NOT EDIT.
module poseidon.build/generated

go {{.Core.GoLine}}

require {{.Core.Path}} {{.Core.Version}}
{{range .Sources}}require {{.Path}} {{.Version}}
{{end}}
replace {{.Core.Path}} => {{.Core.Dir}}
{{range .Sources}}replace {{.Path}} => {{.Dir}}
{{end}}`))

var gatewayTmpl = template.Must(template.New("gateway").Parse(genHeader + `// Command poseidon-gateway is core's gateway
// with the modules poseidon.yaml selects compiled in.
package main

import (
	"os"

	"{{.Core.Path}}/gateway/modules/all"
	"{{.Core.Path}}/gateway/server"
	"{{.Core.Path}}/pkg/moduleapi"
{{if .Compose}}	"{{.Compose}}"
{{end}}{{range .Selected}}	{{.Alias}} "{{.Pkg}}"
{{end}}{{range .Selected}}{{if .KubeTypes}}	{{.Alias}}api "{{.Pkg}}/api/v1alpha1"
{{end}}{{end}})

func main() {
	os.Exit(server.Main(options()))
}

func options() server.Options {
	mods := append(all.Compiled(), []moduleapi.Module{
{{range .Selected}}		{{.Alias}}.New(),
{{end}}	}...)
	opts := server.Options{Modules: mods}
{{- range .Selected}}{{if .KubeTypes}}
	opts.KubeTypes = append(opts.KubeTypes, {{.Alias}}api.AddToScheme)
{{- end}}{{end}}
{{- if .Compose}}
	compose.Gateway(&opts)
{{- end}}
	return opts
}
`))

var operatorTmpl = template.Must(template.New("operator").Parse(genHeader + `// Command manager is core's operator plus the harness adapters of the modules poseidon.yaml selects.
package main

import (
	"os"

	"{{.Core.Path}}/operator/all"
	"{{.Core.Path}}/operator/run"
{{range .Operators}}	{{.Alias}}op "{{.Pkg}}/operator"
{{end}}{{range .Selected}}{{if .Controllers}}{{if .KubeTypes}}	{{.Alias}}api "{{.Pkg}}/api/v1alpha1"
{{end}}	{{.Alias}}controllers "{{.Pkg}}/controllers"
{{end}}{{end}})

func main() {
	opts := all.Options()
{{- range .Selected}}{{if .Controllers}}
{{- if .KubeTypes}}
	opts.KubeTypes = append(opts.KubeTypes, {{.Alias}}api.AddToScheme)
{{- end}}
	opts.Controllers = append(opts.Controllers, {{.Alias}}controllers.Setup)
{{- end}}{{end}}
{{- if .Operators}}
	opts.Harnesses = append(opts.Harnesses,
{{range .Operators}}		{{.Alias}}op.New(),
{{end}}	)
{{- end}}
	os.Exit(run.Main(opts))
}
`))

var toolsTmpl = template.Must(template.New("tools").Parse(`//go:build tools

` + genHeader + `// Package tools keeps the requirements of the binaries module images copy from the go build context.
package tools
{{if .Tools}}
import (
{{range .Tools}}	_ "{{.}}"
{{end}})
{{end}}`))

var probeTmpl = template.Must(template.New("probe").Parse(genHeader + `// Command probe prints what the build needs to know of each compiled-in module, and whether the gateway and
// operator would accept the set.
package main

import (
	"encoding/json"
	"fmt"
	"os"
	"slices"

	"{{.Core.Path}}/gateway/modules/all"
	"{{.Core.Path}}/gateway/server"
	opall "{{.Core.Path}}/operator/all"
	"{{.Core.Path}}/pkg/harness"
	"{{.Core.Path}}/pkg/moduleapi"
{{if .Compose}}	"{{.Compose}}"
{{end}}{{range .Selected}}	{{.Alias}} "{{.Pkg}}"
{{end}}{{range .Selected}}{{if .KubeTypes}}	{{.Alias}}api "{{.Pkg}}/api/v1alpha1"
{{end}}{{end}}{{range .Operators}}	{{.Alias}}op "{{.Pkg}}/operator"
{{end}})

type exposure struct {
	Name   string ` + "`json:\"name\"`" + `
	Port   int32  ` + "`json:\"port\"`" + `
	Public bool   ` + "`json:\"public\"`" + `
}

type module struct {
	ID        string      ` + "`json:\"id\"`" + `
	Core      bool        ` + "`json:\"core\"`" + `
	Requires  []string    ` + "`json:\"requires\"`" + `
	Vessel    *[]exposure ` + "`json:\"vessel\"`" + `
	Harnesses []string    ` + "`json:\"harnesses\"`" + `
	Settings  any         ` + "`json:\"settings\"`" + `
}

type report struct {
	Modules  []module          ` + "`json:\"modules\"`" + `
	Selected []string          ` + "`json:\"selected\"`" + `
	Adapters map[string]string ` + "`json:\"adapters\"`" + `
	Check    string            ` + "`json:\"check\"`" + `
	Install  string            ` + "`json:\"install\"`" + `
}

func describe(m moduleapi.Module, core bool) module {
	man := m.Manifest()
	out := module{ID: man.ID, Core: core, Requires: man.Requires, Harnesses: man.Agents.Harnesses, Settings: man.HelmSettings()}
	if man.Vessel != nil {
		ex := []exposure{}
		for _, e := range man.Vessel.Exposures {
			ex = append(ex, exposure{e.Name, e.Port, e.Public})
		}
		out.Vessel = &ex
	}
	return out
}

func ids(mods []moduleapi.Module) []string {
	var out []string
	for _, m := range mods {
		out = append(out, m.Manifest().ID)
	}
	return out
}

func main() {
	core := all.Compiled()
	sel := []moduleapi.Module{
{{range .Selected}}		{{.Alias}}.New(),
{{end}}	}
	opts := server.Options{Modules: append(slices.Clone(core), sel...)}
{{- range .Selected}}{{if .KubeTypes}}
	opts.KubeTypes = append(opts.KubeTypes, {{.Alias}}api.AddToScheme)
{{- end}}{{end}}
	before := ids(opts.Modules)
{{- if .Compose}}
	compose.Gateway(&opts)
{{- end}}
	r := report{Adapters: map[string]string{}, Selected: ids(sel)}
	coreIDs := ids(core)
	for _, m := range opts.Modules {
		r.Modules = append(r.Modules, describe(m, slices.Contains(coreIDs, m.Manifest().ID)))
	}
	after := ids(opts.Modules)
	slices.Sort(before)
	slices.Sort(after)
	switch {
	case !slices.Equal(before, after):
		r.Check = fmt.Sprintf("compose.Gateway changed the module set from %v to %v: it may only replace a module under its id", before, after)
	case opts.Web != nil:
		r.Check = "compose.Gateway set Options.Web: the build owns the dashboard"
	default:
		if err := server.CheckModules(opts.Modules); err != nil {
			r.Check = err.Error()
		}
	}
	hs := opall.Options().Harnesses
{{range .Operators}}	r.Adapters["{{.ID}}"] = {{.Alias}}op.New().Name()
	hs = append(hs, {{.Alias}}op.New())
{{end}}	if err := harness.Install(hs...); err != nil {
		r.Install = err.Error()
	}
	_ = json.NewEncoder(os.Stdout).Encode(r)
}
`))

// copyFromGo matches a module Dockerfile's `COPY --from=go /<dir>/<bin> …`: the binaries the build hands it.
var copyFromGo = regexp.MustCompile(`(?m)^\s*COPY\s+--from=go\s+(\S+)\s`)

var plainName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*$`)

// goContextBinaries are the <dir>/<bin> pairs a module Dockerfile copies from the go build context.
func goContextBinaries(dockerfile string) ([][2]string, error) {
	raw, err := os.ReadFile(dockerfile)
	if err != nil {
		return nil, err
	}
	var out [][2]string
	for _, m := range copyFromGo.FindAllStringSubmatch(string(raw), -1) {
		parts := strings.Split(strings.TrimPrefix(m[1], "/"), "/")
		if !strings.HasPrefix(m[1], "/") || len(parts) != 2 || !plainName.MatchString(parts[0]) || !plainName.MatchString(parts[1]) {
			return nil, fmt.Errorf("%s: COPY --from=go %s is not a plain /<dir>/<binary>", dockerfile, m[1])
		}
		if pair := [2]string{parts[0], parts[1]}; !slices.Contains(out, pair) {
			out = append(out, pair)
		}
	}
	return out, nil
}

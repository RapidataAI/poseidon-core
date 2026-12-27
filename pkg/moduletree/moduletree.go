// Package moduletree checks a tree of feature modules against docs/design/modules.md, each failure naming
// the file or line to fix: core's gateway/modules, and a deployment's own modules.
package moduletree

import (
	"bufio"
	"fmt"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi/moduletest"
)

const (
	coreModule = "github.com/RapidataAI/poseidon-core"
	crdTypes   = "api/v1alpha1" // the operator's generated CRD types: a contract, like pkg/
	publicList = "hack/apidiff/packages.txt"
	podKit     = "operator/podkit" // pod wiring a module's own controller runs its pods with, a contract too
)

// Tree is one directory of modules and what hooks them up. Paths are relative to Root, with slashes.
type Tree struct {
	Root string
	// Dir holds one directory per module, named for its id.
	Dir string
	// Modules are the ones the tree compiles in, in registry order.
	Modules []moduleapi.Module
	// Deployment is every module the tree's gateway compiles in, its own included; nil means Modules.
	Deployment []moduleapi.Module
	// Registry lists the modules; Composers alone import it, one with a trailing "!" from its tests only.
	Registry  string
	Composers []string
	// OperatorComposers alone import a module's operator half (<Dir>/<id>/operator), "!" as for Composers.
	OperatorComposers []string
	// Kit lists the packages besides pkg/..., api/v1alpha1 and itself a module may import.
	Kit []string
	// SharedAllowed are the deployment's own exceptions: patterns exactly as registered that a shared vessel may call
	// like a private one, each with why. Never a prefix or a catch-all; a module allows its own in Manifest.Shared.
	SharedAllowed map[string]string
	// SharedOptions provision a module (by id) for CheckSharedRoutes, so routes it registers only when configured count.
	SharedOptions map[string][]moduletest.Option
	// UpstreamModules are additional Go module paths whose paths map beside core's (empty in core).
	UpstreamModules []string
	// TodoEdges is how many edges Dir/boundaries.todo holds. Lower it with each line deleted;
	// raising it to fit a new edge is the platform owner's call, in review.
	TodoEdges int
	// EnvExample's POSEIDON_MODULES_ENABLED lists every module, so a local run gets them all; "" for a
	// library tree, which runs no gateway of its own.
	EnvExample string
	// ModuleSettings is the generated file listing the settings core's chart renders: helm/module-settings.yaml in the
	// Go module's root, where poseidon-build reads it. "" is for a tree whose manifests name no Helm path.
	ModuleSettings string
	// ChartHelpers is the file of the tree's own chart that holds core's shared helpers; "" when it has none.
	ChartHelpers string
	// Packs holds a module's skills and rules in <Packs>/<id>/; "" when each module keeps its own.
	Packs string
	// Web is a module's dashboard UI, with <id> for its id; WebRegistry's poseidonModules lists it as WebEntry.
	Web, WebRegistry, WebEntry string
	// PlatformOwner, when set, must own CODEOWNERS' "*" default and co-own every module path.
	PlatformOwner string
	// PlatformSkillsCalling are packs/platform skills allowed to name a module's agent route, each with why.
	PlatformSkillsCalling map[string]string
}

func (tr Tree) deployment() []moduleapi.Module {
	if tr.Deployment == nil {
		return tr.Modules
	}
	return tr.Deployment
}

func (tr Tree) web(id string) string   { return strings.ReplaceAll(tr.Web, "<id>", id) }
func (tr Tree) entry(id string) string { return strings.ReplaceAll(tr.WebEntry, "<id>", id) }
func (tr Tree) abs(rel string) string  { return filepath.Join(tr.Root, filepath.FromSlash(rel)) }

// Check runs every check that needs no database.
func Check(t *testing.T, tr Tree) {
	for name, check := range map[string]func(*testing.T, Tree){
		"OnlyComposersImportAModule":                       onlyComposersImportAModule,
		"ModulesImportOnlyThePublicKitAndThemselves":       modulesImportOnlyThePublicKitAndThemselves,
		"OtherRepositoriesImportOnlyPublicPackages":        otherRepositoriesImportOnlyPublicPackages,
		"ModulesNameCoreTablesOnlyAsListed":                modulesNameCoreTablesOnlyAsListed,
		"EveryModuleDirectoryIsCompiledIn":                 everyModuleDirectoryIsCompiledIn,
		"EveryModuleProvisions":                            everyModuleProvisions,
		"ModuleMigrationsDoNotCreateTheirSchema":           moduleMigrationsDoNotCreateTheirSchema,
		"ModuleMigrationsRunInOneTransaction":              moduleMigrationsRunInOneTransaction,
		"MigrationStreamsHaveUniqueVersionsAndLatest":      migrationStreamsHaveUniqueVersionsAndLatest,
		"EnvExampleEnablesEveryModule":                     envExampleEnablesEveryModule,
		"ModuleSettingsAreGenerated":                       moduleSettingsAreGenerated,
		"ChartHelpersAreCores":                             chartHelpersAreCores,
		"ModuleSkillsLiveInTheirModulePack":                moduleSkillsLiveInTheirModulePack,
		"ModulePathsAreOwnedByTheirOwnersAndPlatformOwner": modulePathsAreOwnedByTheirOwnersAndPlatformOwner,
		"FrontendModulesMatchGoModulesAndTheRegistry":      frontendModulesMatchGoModulesAndTheRegistry,
	} {
		t.Run(name, func(t *testing.T) { check(t, tr) })
	}
}

// moduleDirs are the module directories under Dir, by name.
func (tr Tree) moduleDirs(t *testing.T) []string {
	t.Helper()
	entries, err := os.ReadDir(tr.abs(tr.Dir))
	if err != nil {
		t.Fatal(err)
	}
	var dirs []string
	for _, e := range entries {
		if e.IsDir() && e.Name() != "all" {
			dirs = append(dirs, e.Name())
		}
	}
	return dirs
}

// Manifests are the tree's modules' manifests by id, each validated.
func (tr Tree) Manifests(t *testing.T) map[string]moduleapi.Manifest {
	t.Helper()
	out := map[string]moduleapi.Manifest{}
	for _, m := range tr.Modules {
		man := m.Manifest()
		if err := man.Validate(); err != nil {
			t.Error(err)
		}
		out[man.ID] = man
	}
	return out
}

// inTree reports which compiled-in modules live in Dir; one compiled in from
// another repo has no directory or CODEOWNERS line here.
func (tr Tree) inTree(t *testing.T) map[string]bool {
	t.Helper()
	prefix, _ := filepath.Rel(tr.goModuleRoot(t), tr.abs(tr.Dir))
	prefix = path.Join(tr.goModule(t), filepath.ToSlash(prefix))
	out := map[string]bool{}
	for _, m := range tr.Modules {
		typ := reflect.TypeOf(m)
		for typ.Kind() == reflect.Pointer {
			typ = typ.Elem()
		}
		out[m.Manifest().ID] = strings.HasPrefix(typ.PkgPath(), prefix+"/")
	}
	return out
}

// goModule is the module path in the go.mod that holds Dir, read from its module line.
func (tr Tree) goModule(t *testing.T) string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(tr.goModuleRoot(t), "go.mod"))
	if err != nil {
		t.Fatal(err)
	}
	m := regexp.MustCompile(`(?m)^module\s+(\S+)`).FindSubmatch(raw)
	if m == nil {
		t.Fatalf("%s/go.mod has no module line", tr.goModuleRoot(t))
	}
	return string(m[1])
}

// coreRoot is core's source tree: Root when the tree is core, else the directory Go resolves core's
// module to (a replace, or the module cache once core is a dependency at a tag).
func (tr Tree) coreRoot(t *testing.T) string {
	t.Helper()
	if tr.goModule(t) == coreModule {
		return tr.Root
	}
	cmd := exec.Command("go", "list", "-m", "-f", "{{.Dir}}", coreModule)
	cmd.Dir = tr.goModuleRoot(t)
	var stderr strings.Builder
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil || strings.TrimSpace(string(out)) == "" {
		t.Fatalf("go list -m %s in %s found no directory (%v): %s", coreModule, cmd.Dir, err, stderr.String())
	}
	return strings.TrimSpace(string(out))
}

type importRef struct {
	rel    string
	isOwn  bool
	origin string
}

// relImportRef maps an import path to a Root-relative directory plus its Go module origin: the tree's
// own module by where its go.mod sits, core's and any configured UpstreamModules by their paths inside them.
func relImportRef(ip, own, ownDir string, upstream []string) (importRef, bool) {
	if ip == own {
		return importRef{rel: ownDir, isOwn: true, origin: own}, true
	}
	if rest, ok := strings.CutPrefix(ip, own+"/"); ok {
		return importRef{rel: path.Join(ownDir, rest), isOwn: true, origin: own}, true
	}
	if rest, ok := strings.CutPrefix(ip, coreModule+"/"); ok {
		return importRef{rel: rest, isOwn: false, origin: coreModule}, true
	}
	for _, mod := range upstream {
		if mod == "" {
			continue
		}
		if rest, ok := strings.CutPrefix(ip, mod+"/"); ok {
			return importRef{rel: rest, isOwn: false, origin: mod}, true
		}
	}
	return importRef{}, false
}

// importRefs maps each Go package directory under the Go module that holds Dir (repo-relative) to the
// in-repo and upstream packages its files import; withTests adds the _test.go files.
func (tr Tree) importRefs(t *testing.T, withTests bool) map[string][]importRef {
	t.Helper()
	modRoot, own := tr.goModuleRoot(t), tr.goModule(t)
	ownDir, _ := filepath.Rel(tr.Root, modRoot)
	ownDir = filepath.ToSlash(ownDir)
	absDir := tr.abs(tr.Dir)
	out := map[string][]importRef{}
	err := filepath.WalkDir(modRoot, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			// A module's bin/<name> programs are its code too; any other bin/ is build output.
			moduleBin := d.Name() == "bin" && filepath.Dir(filepath.Dir(p)) == absDir
			switch d.Name() {
			case "node_modules", ".git", "testdata", "dist":
				return filepath.SkipDir
			case "bin":
				if !moduleBin {
					return filepath.SkipDir
				}
			}
			if _, err := os.Stat(filepath.Join(p, "go.mod")); err == nil && p != modRoot {
				relP, _ := filepath.Rel(tr.Root, p)
				if under(filepath.ToSlash(relP), tr.Dir) || p == absDir {
					t.Errorf("%s: nested go.mod under %s bypasses module boundary checks", filepath.ToSlash(relP), tr.Dir)
				}
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(p, ".go") || !withTests && strings.HasSuffix(p, "_test.go") {
			return nil
		}
		f, err := parser.ParseFile(token.NewFileSet(), p, nil, parser.ImportsOnly)
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(tr.Root, filepath.Dir(p))
		rel = filepath.ToSlash(rel)
		for _, imp := range f.Imports {
			ip, err := strconv.Unquote(imp.Path.Value)
			if err != nil {
				return err
			}
			if ref, ok := relImportRef(ip, own, ownDir, tr.UpstreamModules); ok && !slices.Contains(out[rel], ref) {
				out[rel] = append(out[rel], ref)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func (tr Tree) imports(t *testing.T, withTests bool) map[string][]string {
	t.Helper()
	refs := tr.importRefs(t, withTests)
	out := make(map[string][]string, len(refs))
	for pkg, list := range refs {
		for _, r := range list {
			if !slices.Contains(out[pkg], r.rel) {
				out[pkg] = append(out[pkg], r.rel)
			}
		}
	}
	return out
}

// goModuleRoot is the directory of the nearest go.mod at or above Dir.
func (tr Tree) goModuleRoot(t *testing.T) string {
	t.Helper()
	for dir := tr.abs(tr.Dir); ; dir = filepath.Dir(dir) {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir
		}
		if dir == tr.Root || dir == filepath.Dir(dir) {
			t.Fatalf("no go.mod at or above %s", tr.Dir)
		}
	}
}

// under reports whether the repo-relative package dir is prefix or inside it.
func under(dir, prefix string) bool { return dir == prefix || strings.HasPrefix(dir, prefix+"/") }

// isOperatorHalf reports whether the package is a module's operator half, <Dir>/<id>/operator.
func (tr Tree) isOperatorHalf(pkg string) bool {
	rest, ok := strings.CutPrefix(pkg, tr.Dir+"/")
	id, sub, _ := strings.Cut(rest, "/")
	return ok && id != "" && sub == "operator"
}

// Only a main picks the module list; the tests composing a gateway read it too.
// An operator main (and its controller's tests) imports a module's operator half directly instead.
func onlyComposersImportAModule(t *testing.T, tr Tree) {
	code := tr.imports(t, false)
	for pkg, deps := range tr.imports(t, true) {
		if under(pkg, tr.Dir) || pkg == tr.Registry {
			continue
		}
		for _, dep := range deps {
			if !under(dep, tr.Dir) && dep != tr.Registry {
				continue
			}
			composers, entry := tr.Composers, tr.Registry
			if tr.isOperatorHalf(dep) {
				composers, entry = tr.OperatorComposers, dep
			}
			composes := slices.Contains(composers, pkg) ||
				slices.Contains(composers, pkg+"!") && !slices.Contains(code[pkg], dep)
			if dep != entry || !composes {
				t.Errorf("%s imports %s: a module is reached only through %s, from %s",
					pkg, dep, entry, strings.Join(composers, ", "))
			}
		}
	}
}

func (tr Tree) readTodo(t *testing.T) map[string]bool {
	t.Helper()
	name := tr.Dir + "/boundaries.todo"
	f, err := os.Open(tr.abs(name))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	todo := map[string]bool{}
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		from, to, ok := strings.Cut(line, "->")
		if !ok {
			t.Fatalf("%s: %q is not \"<module package> -> <imported package>\"", name, line)
		}
		if under(strings.TrimSpace(to), tr.Dir) {
			t.Errorf("%s: %q: a module never imports another module, so no such edge can be listed", name, line)
		}
		todo[strings.TrimSpace(from)+" -> "+strings.TrimSpace(to)] = true
	}
	if len(todo) != tr.TodoEdges {
		t.Errorf("%s holds %d edges and TodoEdges is %d: lower TodoEdges as lines go, never raise it to fit a new one",
			name, len(todo), tr.TodoEdges)
	}
	return todo
}

// Outside core's repository every package, not only a module's, takes from core only what core keeps compatible
// (docs/design/contracts.md).
func otherRepositoriesImportOnlyPublicPackages(t *testing.T, tr Tree) {
	if tr.goModule(t) == coreModule {
		return
	}
	raw, err := os.ReadFile(filepath.Join(tr.coreRoot(t), filepath.FromSlash(publicList)))
	if err != nil {
		t.Fatal(err)
	}
	public := strings.Fields(regexp.MustCompile(`(?m)^#.*$`).ReplaceAllString(string(raw), ""))
	for pkg, refs := range tr.importRefs(t, true) {
		for _, ref := range refs {
			if ref.origin == coreModule && !slices.Contains(public, ref.rel) {
				t.Errorf("%s -> core's %s: core does not keep that package compatible; ask for it on core's %s",
					pkg, ref.rel, publicList)
			}
		}
	}
}

// A module imports pkg/..., the CRD types, the tree's kit and itself; anything else must be a listed, shrinking debt.
func modulesImportOnlyThePublicKitAndThemselves(t *testing.T, tr Tree) {
	todo := tr.readTodo(t)
	seen := map[string]bool{}
	depth := len(strings.Split(tr.Dir, "/")) + 1
	for pkg, refs := range tr.importRefs(t, true) {
		if !under(pkg, tr.Dir) || pkg == tr.Dir || under(pkg, tr.Dir+"/all") {
			continue
		}
		self := strings.Join(strings.Split(pkg, "/")[:depth], "/")
		for _, ref := range refs {
			dep := ref.rel
			if under(dep, "pkg") || under(dep, crdTypes) || under(dep, podKit) || (ref.isOwn && under(dep, self)) ||
				slices.ContainsFunc(tr.Kit, func(k string) bool { return under(dep, k) }) {
				continue
			}
			edge := pkg + " -> " + dep
			if under(dep, tr.Dir) {
				seen[edge] = true
				t.Errorf("%s: modules never import each other; move what both need into pkg/", edge)
				continue
			}
			if todo[edge] {
				seen[edge] = true
				continue
			}
			t.Errorf("%s: a module may import only pkg/..., %s, %s, %s and itself (or list the edge in %s/boundaries.todo)",
				edge, crdTypes, podKit, strings.Join(tr.Kit, ", "), tr.Dir)
		}
	}
	for edge := range todo {
		if !seen[edge] && !strings.Contains(edge, sqlEdge) {
			t.Errorf("%s/boundaries.todo lists %q, which no longer exists: delete the line", tr.Dir, edge)
		}
	}
}

func everyModuleDirectoryIsCompiledIn(t *testing.T, tr Tree) {
	compiled, local := tr.Manifests(t), tr.inTree(t)
	dirs := tr.moduleDirs(t)
	for _, d := range dirs {
		if _, ok := compiled[d]; !ok {
			t.Errorf("%s/%s is not in the tree's registry (or its manifest ID differs from the directory name)", tr.Dir, d)
		}
	}
	for id := range compiled {
		if local[id] && !slices.Contains(dirs, id) {
			t.Errorf("module %s is compiled in but has no %s/%s directory", id, tr.Dir, id)
		}
	}
}

// Every compiled-in module provisions on the test host, so a registration mistake fails
// here rather than as a failed module in a booting gateway.
func everyModuleProvisions(t *testing.T, tr Tree) {
	for _, m := range tr.Modules {
		t.Run(m.Manifest().ID, func(t *testing.T) { moduletest.New(t, m) })
	}
}

// The host creates each schema; CREATE SCHEMA in a migration needs CREATE on the
// database even when the schema exists, which a production role may not have.
func moduleMigrationsDoNotCreateTheirSchema(t *testing.T, tr Tree) {
	files, err := filepath.Glob(filepath.Join(tr.abs(tr.Dir), "*", "migrations", "*.sql"))
	if err != nil {
		t.Fatal(err)
	}
	createSchema := regexp.MustCompile(`(?i)\bcreate\s+schema\b`)
	for _, f := range files {
		raw, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		if createSchema.Match(raw) {
			rel, _ := filepath.Rel(tr.Root, f)
			t.Errorf("%s creates a schema: drop it; declare the schema to sqlc in sqlc_schema.sql instead", rel)
		}
	}
}

// A local run from the env example gets every compiled-in module, as the deployments do.
func envExampleEnablesEveryModule(t *testing.T, tr Tree) {
	if tr.EnvExample == "" {
		return
	}
	raw, err := os.ReadFile(tr.abs(tr.EnvExample))
	if err != nil {
		t.Fatal(err)
	}
	const key = "POSEIDON_MODULES_ENABLED"
	var listed []string
	found := false
	for l := range strings.SplitSeq(string(raw), "\n") {
		if v, ok := strings.CutPrefix(l, key+"="); ok {
			found = true
			for id := range strings.SplitSeq(v, ",") {
				listed = append(listed, strings.TrimSpace(id))
			}
		}
	}
	if !found {
		t.Fatalf("%s has no %s line", tr.EnvExample, key)
	}
	for id := range tr.Manifests(t) {
		if !slices.Contains(listed, id) {
			t.Errorf("%s's %s omits %s, so a local gateway would not run it", tr.EnvExample, key, id)
		}
	}
	for _, id := range listed {
		if !slices.ContainsFunc(tr.deployment(), func(m moduleapi.Module) bool { return m.Manifest().ID == id }) {
			t.Errorf("%s's %s lists %q, which no compiled-in module is", tr.EnvExample, key, id)
		}
	}
}

// platformSkills are the packs/platform skill directories, symlinks left out as packs.Load does.
func (tr Tree) platformSkills(t *testing.T) map[string]string {
	t.Helper()
	dir := filepath.Join(tr.coreRoot(t), "packs", "platform", "skills")
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]string{}
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(dir, e.Name(), "SKILL.md"))
		if err != nil {
			t.Fatal(err)
		}
		out[e.Name()] = string(raw)
	}
	return out
}

// A module's skills live in <Packs>/<id>/, under a directory named for a compiled-in module, and
// no platform skill calls a module's route: its skill would then load where the module is off.
func moduleSkillsLiveInTheirModulePack(t *testing.T, tr Tree) {
	mans := tr.Manifests(t)
	var dirs []os.DirEntry
	if tr.Packs != "" {
		var err error
		if dirs, err = os.ReadDir(tr.abs(tr.Packs)); err != nil && !os.IsNotExist(err) {
			t.Fatal(err)
		}
	}
	for _, d := range dirs {
		if _, ok := mans[d.Name()]; !ok {
			t.Errorf("%s/%s names no compiled-in module", tr.Packs, d.Name())
		}
	}
	for name, raw := range tr.platformSkills(t) {
		for id, man := range mans {
			for _, prefix := range man.Paths.Agent {
				if _, ok := tr.PlatformSkillsCalling[name]; !ok && strings.Contains(raw, prefix) {
					t.Errorf("packs/platform/skills/%s calls %s, a route of %s: move it to %s/%s/skills/",
						name, prefix, id, tr.Packs, id)
				}
			}
		}
	}
}

type ownerLine struct {
	pattern string
	owners  []string
}

// codeowners lists CODEOWNERS rules in file order; the last one matching a path wins.
func (tr Tree) codeowners(t *testing.T) []ownerLine {
	t.Helper()
	raw, err := os.ReadFile(tr.abs(".github/CODEOWNERS"))
	if err != nil {
		t.Fatal(err)
	}
	var out []ownerLine
	for l := range strings.SplitSeq(string(raw), "\n") {
		f := strings.Fields(l)
		// An ownerless line still matches, and GitHub applies it: it leaves its paths without an owner.
		if len(f) < 1 || strings.HasPrefix(f[0], "#") {
			continue
		}
		out = append(out, ownerLine{f[0], f[1:]})
	}
	return out
}

// reaches reports whether a CODEOWNERS pattern owns dir itself, an ancestor of it, or
// (an unanchored glob such as "*.go") files inside it.
func reaches(pattern, dir string) bool {
	segs := strings.Split(strings.Trim(dir, "/"), "/")
	p := strings.TrimSuffix(strings.TrimSuffix(strings.TrimSuffix(pattern, "/"), "/**"), "/*")
	if !strings.Contains(strings.TrimPrefix(p, "/"), "/") && !strings.HasPrefix(p, "/") {
		if strings.ContainsAny(p, "*?[") {
			return true
		}
		return slices.ContainsFunc(segs, func(s string) bool { ok, _ := path.Match(p, s); return ok })
	}
	want := strings.Split(strings.Trim(p, "/"), "/")
	for i, w := range want {
		if w == "**" {
			return true
		}
		if i >= len(segs) {
			return false
		}
		if ok, _ := path.Match(w, segs[i]); !ok {
			return false
		}
	}
	return true
}

// inside reports whether a CODEOWNERS pattern owns something below dir without owning
// dir itself: an anchored "/gateway/modules/*/migrations/", or an unanchored name found there.
func inside(root, pattern, dir string) bool {
	p := strings.TrimSuffix(pattern, "/")
	if strings.HasPrefix(p, "/") || strings.Contains(p, "/") {
		want := strings.Split(strings.Trim(p, "/"), "/")
		segs := strings.Split(strings.Trim(dir, "/"), "/")
		if len(want) <= len(segs) {
			return false
		}
		for i, s := range segs {
			if ok, _ := path.Match(want[i], s); !ok && want[i] != "**" {
				return false
			}
		}
		return true
	}
	base := filepath.Join(root, filepath.FromSlash(strings.Trim(dir, "/")))
	found := false
	_ = filepath.WalkDir(base, func(f string, d fs.DirEntry, err error) error {
		if err != nil || found {
			return err
		}
		if ok, _ := path.Match(p, d.Name()); ok && f != base {
			found = true
		}
		return nil
	})
	return found
}

func modulePathsAreOwnedByTheirOwnersAndPlatformOwner(t *testing.T, tr Tree) {
	lines := tr.codeowners(t)
	star := -1 // GitHub applies the last matching line
	for i, l := range lines {
		if l.pattern == "*" {
			star = i
		}
	}
	if tr.PlatformOwner != "" && (star < 0 || !slices.Contains(lines[star].owners, tr.PlatformOwner)) {
		t.Fatal(".github/CODEOWNERS lost its \"* " + tr.PlatformOwner + "\" default")
	}
	local := tr.inTree(t)
	// A module's hooks.yaml can widen session egress and public ingress, so the platform owner alone owns it.
	hooks := "/" + tr.Dir + "/*/hooks.yaml"
	for id, man := range tr.Manifests(t) {
		if !local[id] {
			continue
		}
		var paths []string
		candidates := []string{tr.Dir + "/" + id, tr.web(id)}
		if tr.Packs != "" {
			candidates = append(candidates, tr.Packs+"/"+id)
		}
		for _, p := range candidates {
			covered := slices.ContainsFunc(paths, func(have string) bool { return under(p, have) })
			if _, err := os.Stat(tr.abs(p)); err == nil && !covered {
				paths = append(paths, p)
			}
		}
		want := slices.Clone(man.Owners)
		if tr.PlatformOwner != "" {
			want = append(want, tr.PlatformOwner)
		}
		want = ownerSet(want)
		for _, rel := range paths {
			p := "/" + rel + "/"
			at := slices.IndexFunc(lines, func(l ownerLine) bool { return l.pattern == p })
			switch {
			case at < 0:
				t.Errorf(".github/CODEOWNERS has no line for %s; want %s", p, strings.Join(want, " "))
				continue
			case at < star:
				t.Errorf(".github/CODEOWNERS: %s sits above \"*\", which then overrides it", p)
			}
			if have := ownerSet(lines[at].owners); !slices.Equal(have, want) {
				t.Errorf(".github/CODEOWNERS: %s lists %s; want the manifest's owners and any platform owner, %s",
					p, strings.Join(have, " "), strings.Join(want, " "))
			}
			for _, later := range lines[at+1:] {
				switch {
				case later.pattern == hooks:
				case reaches(later.pattern, p):
					t.Errorf(".github/CODEOWNERS: %q below %s takes over its files: move it above", later.pattern, p)
				case inside(tr.Root, later.pattern, p) &&
					slices.ContainsFunc(want, func(o string) bool { return !slices.Contains(later.owners, o) }):
					t.Errorf(".github/CODEOWNERS: %q below %s takes some of its files from %s: list them too, or move it above",
						later.pattern, p, strings.Join(want, " "))
				}
			}
		}
	}
	// Required once a module ships hooks.yaml: a pattern matching no file fails the Code owners check.
	if shipped, _ := filepath.Glob(tr.abs(tr.Dir + "/*/hooks.yaml")); len(shipped) > 0 {
		if msg := hooksOwnerProblem(lines, hooks, tr.PlatformOwner); msg != "" {
			t.Error(".github/CODEOWNERS: " + msg)
		}
	}
}

// hooksOwnerProblem is what is wrong with the line giving every module's hooks.yaml to the platform owner alone:
// missing, followed by a line (in the modules tree, or an unanchored glob) that GitHub would apply instead, or
// naming anyone else.
func hooksOwnerProblem(lines []ownerLine, hooks, owner string) string {
	at := -1
	for i, l := range lines {
		if l.pattern == hooks {
			at = i
		}
	}
	tree := strings.TrimSuffix(hooks, "*/hooks.yaml")
	switch {
	case owner == "":
		return ""
	case at < 0:
		return fmt.Sprintf("no %s %s line: a module's hooks.yaml is the platform owner's", hooks, owner)
	case !slices.Equal(ownerSet(lines[at].owners), []string{owner}):
		return fmt.Sprintf("%s lists %s; want only the platform owner %s", hooks, strings.Join(lines[at].owners, " "), owner)
	}
	for _, l := range lines[at+1:] {
		// A pattern with a slash inside is anchored at the root with or without its leading one.
		anchored := l.pattern
		if strings.Contains(strings.TrimSuffix(strings.TrimPrefix(anchored, "/"), "/"), "/") {
			anchored = "/" + strings.TrimPrefix(anchored, "/")
		}
		if strings.HasPrefix(anchored, tree) || !strings.Contains(strings.TrimSuffix(l.pattern, "/"), "/") ||
			reaches(l.pattern, tree+"x/") || strings.HasSuffix(l.pattern, "hooks.yaml") {
			return fmt.Sprintf("%q below %s takes hooks.yaml back: move %s below every module line", l.pattern, hooks, hooks)
		}
	}
	return ""
}

func ownerSet(owners []string) []string {
	set := slices.Clone(owners)
	slices.Sort(set)
	return slices.Compact(set)
}

var frontendID = regexp.MustCompile(`\bid:\s*'([^']+)'`)

// Each dashboard module exports its own id, belongs to a Go module and is listed in the registry.
func frontendModulesMatchGoModulesAndTheRegistry(t *testing.T, tr Tree) {
	registry, err := os.ReadFile(tr.abs(tr.WebRegistry))
	if err != nil {
		t.Fatal(err)
	}
	compiled := tr.Manifests(t)
	dirs, err := filepath.Glob(tr.abs(tr.web("*")))
	if err != nil {
		t.Fatal(err)
	}
	for _, dir := range dirs {
		if info, err := os.Stat(dir); err != nil || !info.IsDir() {
			continue
		}
		rel, _ := filepath.Rel(tr.Root, dir)
		rel = filepath.ToSlash(rel)
		name := moduleIDOf(tr.Web, rel)
		var index []byte
		for _, f := range []string{"index.tsx", "index.ts"} {
			if index, err = os.ReadFile(filepath.Join(dir, f)); err == nil {
				break
			}
		}
		if index == nil {
			t.Errorf("%s has no index.ts(x) exporting defineModule", rel)
			continue
		}
		m := frontendID.FindSubmatch(index)
		if m == nil || string(m[1]) != name {
			t.Errorf("%s/index: its defineModule id must be %q", rel, name)
		}
		if _, ok := compiled[name]; !ok {
			t.Errorf("frontend module %s has no Go module with that ID in the tree's registry", name)
		}
		if !strings.Contains(string(registry), "'"+tr.entry(name)+"'") {
			t.Errorf("%s does not list '%s' in poseidonModules", tr.WebRegistry, tr.entry(name))
		}
	}
}

// moduleIDOf reads the <id> segment of rel against the Web pattern.
func moduleIDOf(pattern, rel string) string {
	p, r := strings.Split(pattern, "/"), strings.Split(rel, "/")
	for i := range p {
		if p[i] == "<id>" && i < len(r) {
			return r[i]
		}
	}
	return ""
}

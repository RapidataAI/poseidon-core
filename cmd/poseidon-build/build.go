package main

import (
	"archive/tar"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
)

// workdir is the build's scratch tree: src/ the clones, gen/ the generated Go module, out/ what Publish pushes,
// context/ a local module image's staged build context and trees/ an image unpacked for lint (removed after).
type workdir string

func (w workdir) core() string { return filepath.Join(string(w), "src", "core") }
func (w workdir) repo(s Source) string {
	if s.dir != "" {
		return s.dir
	}
	return filepath.Join(string(w), "src", s.name())
}
func (w workdir) modRoot(s Source) string {
	return filepath.Join(w.repo(s), filepath.FromSlash(s.Path))
}
func (w workdir) gen() string { return filepath.Join(string(w), "gen") }

// scratchTree is where a module image's filesystem is unpacked for lint: outside out/, which publish receives.
func (w workdir) scratchTree(id string) string { return filepath.Join(string(w), "trees", id) }

// freshScratchTree is scratchTree with whatever a killed earlier run left there removed.
func (w workdir) freshScratchTree(id string) (string, error) {
	tree := w.scratchTree(id)
	return tree, os.RemoveAll(tree)
}
func (w workdir) out(p ...string) string {
	return filepath.Join(append([]string{string(w), "out"}, p...)...)
}

// coreRepo is where core is cloned from; a fork or mirror sets POSEIDON_BUILD_CORE_GIT.
func coreRepo() string {
	if r := os.Getenv("POSEIDON_BUILD_CORE_GIT"); r != "" {
		return r
	}
	return "https://github.com/RapidataAI/poseidon-core"
}

// localCore is a core checkout to build against instead of the release, set by -core-dir: core's own CI
// builds its fixture against the commit under test.
var localCore string

// cloneCore copies core at commit, from the release repository or the local checkout.
func cloneCore(dir, commit string) error {
	if localCore == "" {
		return cloneAt(coreRepo(), commit, dir)
	}
	if err := os.RemoveAll(dir); err != nil {
		return err
	}
	if err := run("", "git", "clone", "-q", "--no-hardlinks", localCore, dir); err != nil {
		return err
	}
	return run(dir, "git", "checkout", "-q", "--detach", commit)
}

// plan is a fetched build, generated and probed: everything update and build decide from.
type plan struct {
	cfg      Config
	core     goModule
	sources  []goModule
	selected []selected
	owner    []int // owner[i] is the source index of selected[i]
	report   probeReport
	images   Images
	facts    deployFacts
	values   []byte
}

// fetchAll clones core and every source at their pinned commits.
func fetchAll(w workdir, c Config) error {
	if err := cloneCore(w.core(), c.Core.Commit); err != nil {
		return err
	}
	names := map[string]bool{}
	for _, s := range c.Sources {
		if s.Local != "" {
			continue
		}
		if names[s.name()] {
			return fmt.Errorf("two sources clone into %s; give one a different path", s.name())
		}
		names[s.name()] = true
		if err := cloneAt(s.Git, s.Commit, w.repo(s)); err != nil {
			return err
		}
	}
	return nil
}

// checkedModules reads the clones' go.mod files, running nothing, and refuses versions that do not go together.
func checkedModules(w workdir, c Config) (goModule, []goModule, error) {
	core, err := readGoModule(w.core())
	if err != nil {
		return core, nil, err
	}
	core.Version = c.Core.Version
	sources, err := sourceModules(w, c)
	if err != nil {
		return core, nil, err
	}
	seen := map[string]bool{core.Path: true}
	var refs []string
	for i, m := range sources {
		if seen[m.Path] {
			return core, nil, fmt.Errorf("sources[%d] is Go module %s, which the build already has", i, m.Path)
		}
		seen[m.Path] = true
		refs = append(refs, c.Sources[i].Ref)
	}
	errs := []error{checkVersions(core, c.Core.Version, sources, refs)}
	for i, s := range c.Sources {
		if s.Local != "" {
			errs = append(errs, checkLocalPins(sources[i], core.Path, c.Core.Version, sources, refs))
		}
	}
	return core, sources, errors.Join(errs...)
}

// planBuild reads the clones, writes the generated module, runs the probe and derives the images and values.
func planBuild(w workdir, c Config) (plan, error) {
	p := plan{cfg: c}
	var err error
	if p.core, p.sources, err = checkedModules(w, c); err != nil {
		return p, err
	}
	n := 0
	for i, s := range c.Sources {
		sel, err := findSelected(p.sources[i], s.Modules, &n)
		if err != nil {
			return p, err
		}
		for range sel {
			p.owner = append(p.owner, i)
		}
		p.selected = append(p.selected, sel...)
	}
	var compose string
	for i, s := range c.Sources {
		if s.Local == "" {
			continue
		}
		if hasGoFiles(filepath.Join(p.sources[i].Dir, "compose")) {
			compose = p.sources[i].Path + "/compose"
		}
	}
	tools, err := goTools(p)
	if err != nil {
		return p, err
	}
	g := genInput{Core: p.core, Sources: p.sources, Selected: p.selected, Tools: tools, Compose: compose}
	if err := writeGenerated(w.gen(), g); err != nil {
		return p, err
	}
	if _, err := goCmd(w.gen(), nil, "mod", "tidy"); err != nil {
		return p, err
	}
	out, err := runProbe(w.gen())
	if err != nil {
		return p, err
	}
	if p.report, err = parseProbe(out); err != nil {
		return p, err
	}
	if err := checkProbe(p.report, p.selected); err != nil {
		return p, err
	}
	byID := map[string]probeModule{}
	for _, m := range p.report.Modules {
		byID[m.ID] = m
	}
	for _, s := range p.selected {
		if s.Operator || s.Controllers {
			p.images.Operator = true
		}
		for _, b := range s.Bins {
			p.images.GatewayBins = append(p.images.GatewayBins, GatewayBin{Module: s.ID, Name: b})
		}
		switch {
		case byID[s.ID].Vessel != nil:
			p.images.BuiltModules = append(p.images.BuiltModules, s.ID)
		case s.Packs:
			p.images.PlatformPacks = append(p.images.PlatformPacks, s.ID)
		}
	}
	for _, m := range vesselModules(p.report) {
		if m.Core {
			p.images.CoreModules = append(p.images.CoreModules, m.ID)
		}
	}
	if err := p.images.checkBins(c); err != nil {
		return p, err
	}
	facts, err := readDeployFacts(c, w)
	if err != nil {
		return p, err
	}
	if err := checkModuleSettings(w, p.report, facts); err != nil {
		return p, err
	}
	p.facts = facts
	p.values = renderValues(c, buildTag(c), p.images, p.report, facts)
	return p, nil
}

// ownerOf is the index of the source that compiles module id in.
func (p plan) ownerOf(id string) int {
	return p.owner[slices.IndexFunc(p.selected, func(s selected) bool { return s.ID == id })]
}

// goTools are the packages the build compiles besides the gateway and operator, so go mod tidy keeps their
// requirements: poseidon-init, every module's gateway binary and each binary a module image copies.
func goTools(p plan) ([]string, error) {
	tools := []string{p.core.Path + "/cmd/poseidon-init"}
	for i, s := range p.selected {
		for _, b := range s.Bins {
			tools = append(tools, p.sources[p.owner[i]].Path+"/modules/"+s.ID+"/bin/"+b)
		}
	}
	for i, s := range p.selected {
		if !s.Image {
			continue
		}
		bins, err := goContextBinaries(filepath.Join(s.Dir, "image", "Dockerfile"))
		if err != nil {
			return nil, err
		}
		src := p.sources[p.owner[i]]
		for _, b := range bins {
			if !hasGoFiles(filepath.Join(src.Dir, "cmd", b[1])) {
				return nil, fmt.Errorf("%s copies /%s/%s from the go context, but %s has no cmd/%s",
					s.ID, b[0], b[1], src.Path, b[1])
			}
			if pkg := src.Path + "/cmd/" + b[1]; !slices.Contains(tools, pkg) {
				tools = append(tools, pkg)
			}
		}
	}
	return tools, nil
}

func standalonePacks(src goModule, id string) string {
	return filepath.Join(src.Dir, "packs", "modules", id)
}

func dirExists(p string) bool {
	st, err := os.Stat(p)
	return err == nil && st.IsDir()
}

// goCmd runs the go tool in dir with no private-module lookups: core and every source are replaced by clones.
func goCmd(dir string, env []string, args ...string) ([]byte, error) {
	// GOWORK=off: a go.work above the work directory must not pull its modules into the generated one.
	return goIn(dir, append(append(childEnv(), "GOFLAGS=-mod=mod", "GOTOOLCHAIN=auto", "GOWORK=off"), env...), args...)
}

func goIn(dir string, env []string, args ...string) ([]byte, error) {
	cmd := exec.Command("go", args...)
	cmd.Dir, cmd.Env = dir, env
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("go %s: %w\n%s", strings.Join(args, " "), err, tail(errb.String()))
	}
	return out.Bytes(), nil
}

// runProbe runs the generated probe, which executes module code, in an environment of its own: no token, and an
// empty home, so neither git's nor npm's config is found (ADR 0006). go mod tidy already downloaded every module.
func runProbe(gen string) ([]byte, error) {
	dirs, err := goCmd(gen, nil, "env", "GOPATH", "GOMODCACHE", "GOCACHE")
	if err != nil {
		return nil, err
	}
	at := strings.Split(strings.TrimSpace(string(dirs)), "\n")
	if len(at) != 3 {
		return nil, fmt.Errorf("go env printed %q", dirs)
	}
	home, err := os.MkdirTemp("", "poseidon-build-probe-")
	if err != nil {
		return nil, err
	}
	defer func() { _ = os.RemoveAll(home) }()
	return goIn(gen, []string{"PATH=" + os.Getenv("PATH"), "HOME=" + home, "TMPDIR=" + os.TempDir(), "GOPATH=" + at[0],
		"GOMODCACHE=" + at[1], "GOCACHE=" + at[2], "GOPROXY=off", "GOFLAGS=-mod=mod", "GOTOOLCHAIN=auto", "GOWORK=off"},
		"run", "./probe")
}

func run(dir string, name string, args ...string) error {
	if err := command(dir, name, args...).Run(); err != nil {
		return fmt.Errorf("%s %s: %w", name, strings.Join(args, " "), err)
	}
	return nil
}

// command runs a tool on the sources' files with the git read token kept out of its environment.
func command(dir, name string, args ...string) *exec.Cmd {
	cmd := exec.Command(name, args...)
	cmd.Dir = dir
	cmd.Stdout, cmd.Stderr = os.Stderr, os.Stderr
	cmd.Env = childEnv()
	return cmd
}

// childEnv is this process's environment without the git read token: no source code runs beside it.
func childEnv() []string {
	return slices.DeleteFunc(os.Environ(), func(kv string) bool { return strings.HasPrefix(kv, envGitToken+"=") })
}

func tail(s string) string {
	lines := strings.Split(strings.TrimSpace(s), "\n")
	if len(lines) > 40 {
		lines = lines[len(lines)-40:]
	}
	return strings.Join(lines, "\n")
}

var linuxAmd64 = []string{"CGO_ENABLED=0", "GOOS=linux", "GOARCH=amd64"}

// sourceModules reads each source's go.mod from its clone or checkout, running nothing.
func sourceModules(w workdir, c Config) ([]goModule, error) {
	var out []goModule
	for _, s := range c.Sources {
		m, err := readGoModule(w.modRoot(s))
		if err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, nil
}

// buildAll builds every artifact Publish pushes into out/: binaries, packs, module image layouts.
func buildAll(w workdir, p plan, ws workspace, valuesFile, lock string) error {
	if valuesFile != "" {
		presets, err := readPresets(w)
		if err != nil {
			return err
		}
		if err := checkEnabled(valuesFile, p.report, presets); err != nil {
			return err
		}
	}
	if err := os.RemoveAll(w.out()); err != nil {
		return err
	}
	if err := buildDashboard(w, p, ws, lock); err != nil {
		return err
	}
	for _, b := range p.images.GatewayBins {
		pkg := p.sources[p.ownerOf(b.Module)].Path + "/modules/" + b.Module + "/bin/" + b.Name
		out := w.out("bin", "gateway", b.file())
		if _, err := goCmd(w.gen(), linuxAmd64, "build", "-trimpath", "-o", out, pkg); err != nil {
			return err
		}
	}
	gateway := w.out("bin", "poseidon-gateway")
	if _, err := goCmd(w.gen(), linuxAmd64, "build", "-trimpath", "-o", gateway, "./gateway"); err != nil {
		return err
	}
	if p.images.Operator {
		manager := w.out("bin", "manager")
		if _, err := goCmd(w.gen(), linuxAmd64, "build", "-trimpath", "-o", manager, "./operator"); err != nil {
			return err
		}
	}
	if err := collectPacks(w, p); err != nil {
		return err
	}
	if err := buildModuleImages(w, p); err != nil {
		return err
	}
	images, _ := json.MarshalIndent(p.images, "", "  ")
	if err := os.WriteFile(w.out("images.json"), images, 0o644); err != nil {
		return err
	}
	return os.WriteFile(w.out("poseidon.values.yaml"), p.values, 0o644)
}

// collectPacks writes out/packs (what the gateway lists) and out/platform-packs (what vessels get from the
// platform for a module with no vessel image).
func collectPacks(w workdir, p plan) error {
	if err := copyTree(filepath.Join(w.core(), "packs"), w.out("packs"), false); err != nil {
		return err
	}
	imagePacks, _ := filepath.Glob(filepath.Join(w.core(), "gateway", "modules", "*", "image", "packs"))
	for _, dir := range imagePacks {
		id := filepath.Base(filepath.Dir(filepath.Dir(dir)))
		if err := copyTree(dir, w.out("packs", "modules", id), true); err != nil {
			return err
		}
	}
	for i, s := range p.selected {
		dst := w.out("packs", "modules", s.ID)
		if dirExists(dst) {
			return fmt.Errorf("module %s's packs collide with a core module's", s.ID)
		}
		for _, dir := range []string{standalonePacks(p.sources[p.owner[i]], s.ID), filepath.Join(s.Dir, "image", "packs")} {
			if !dirExists(dir) {
				continue
			}
			if err := copyTree(dir, dst, true); err != nil {
				return err
			}
		}
		if slices.Contains(p.images.PlatformPacks, s.ID) {
			if err := copyTree(standalonePacks(p.sources[p.owner[i]], s.ID), w.out("platform-packs", s.ID), false); err != nil {
				return err
			}
		}
	}
	return nil
}

// copyTree copies src into dst; merge lets dst exist but refuses a file both have.
func copyTree(src, dst string, merge bool) error {
	if !merge && dirExists(dst) {
		return fmt.Errorf("%s already exists", dst)
	}
	return filepath.WalkDir(src, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(src, path)
		to := filepath.Join(dst, rel)
		info, err := d.Info()
		if err != nil {
			return err
		}
		switch {
		case d.IsDir():
			return os.MkdirAll(to, 0o755)
		case !info.Mode().IsRegular():
			return fmt.Errorf("%s: only regular files and directories are copied", path)
		}
		if _, err := os.Lstat(to); err == nil {
			return fmt.Errorf("%s: two packs ship this file", to)
		}
		in, err := os.Open(path)
		if err != nil {
			return err
		}
		defer func() { _ = in.Close() }()
		mode := os.FileMode(0o644)
		if info.Mode()&0o111 != 0 {
			mode = 0o755
		}
		f, err := os.OpenFile(to, os.O_CREATE|os.O_EXCL|os.O_WRONLY, mode)
		if err != nil {
			return err
		}
		if _, err := io.Copy(f, in); err != nil {
			_ = f.Close()
			return err
		}
		return f.Close()
	})
}

// buildModuleImages builds each selected module's vessel image into an OCI layout and lints its tree.
func buildModuleImages(w workdir, p plan) error {
	initBin := w.out("tools", "poseidon-init")
	if len(p.images.BuiltModules) > 0 {
		if _, err := goCmd(w.gen(), nil, "build", "-o", initBin, p.core.Path+"/cmd/poseidon-init"); err != nil {
			return err
		}
	}
	for i, s := range p.selected {
		if !slices.Contains(p.images.BuiltModules, s.ID) {
			continue
		}
		src := p.sources[p.owner[i]]
		if !s.Image {
			packs := standalonePacks(src, s.ID)
			if p.cfg.Sources[p.owner[i]].Local != "" {
				ctx, err := stageLocalContext(w, src.Dir, s.ID)
				if err != nil {
					return err
				}
				packs = filepath.Join(ctx, "packs", "modules", s.ID)
			}
			if err := buildPacksImage(w, initBin, packs, s.ID); err != nil {
				return err
			}
			continue
		}
		dockerfile := filepath.Join(s.Dir, "image", "Dockerfile")
		bins, err := goContextBinaries(dockerfile)
		if err != nil {
			return err
		}
		ctx := w.out("go-context", s.ID)
		if err := os.MkdirAll(ctx, 0o755); err != nil {
			return err
		}
		for _, b := range bins {
			bin := filepath.Join(ctx, b[0], b[1])
			if _, err := goCmd(w.gen(), linuxAmd64, "build", "-trimpath", "-o", bin, src.Path+"/cmd/"+b[1]); err != nil {
				return err
			}
		}
		// Timestamps from the source commit, so an unchanged module rebuilds to the same layers and nodes keep them.
		epoch, err := headTime(w.repo(p.cfg.Sources[p.owner[i]]))
		if err != nil {
			return err
		}
		layout := w.out("modules", s.ID)
		context := src.Dir
		if p.cfg.Sources[p.owner[i]].Local != "" {
			// A local module builds from its own two trees, so its input tag covers everything the build reads.
			if context, err = stageLocalContext(w, src.Dir, s.ID); err != nil {
				return err
			}
			dockerfile = filepath.Join(context, "modules", s.ID, "image", "Dockerfile")
		}
		cmd := exec.Command("docker", "buildx", "build", "--platform", "linux/amd64", "--provenance=false", "--sbom=false",
			"-f", dockerfile, "--build-context", "go="+ctx,
			"--output", "type=oci,tar=false,rewrite-timestamp=true,dest="+layout, context)
		cmd.Dir, cmd.Stdout, cmd.Stderr = context, os.Stderr, os.Stderr
		cmd.Env = append(childEnv(), "SOURCE_DATE_EPOCH="+epoch)
		if err := cmd.Run(); err != nil {
			return fmt.Errorf("build %s's image: %w (the OCI exporter needs a docker-container builder: "+
				"docker buildx create --use)", s.ID, err)
		}
		// The tree linted is the one pushed: extracted from the layout, not built a second time, and dropped after.
		tree, err := w.freshScratchTree(s.ID)
		if err == nil {
			err = extractLayout(layout, tree)
		}
		if err == nil {
			err = checkModuleJSON(tree, s.ID)
		}
		if err == nil {
			err = run(src.Dir, initBin, "lint-module", tree)
		}
		if err := errors.Join(err, os.RemoveAll(tree)); err != nil {
			return err
		}
	}
	return nil
}

// stageLocalContext copies a local module's modules/<id> and packs/modules/<id> into a build context of their own,
// regular files only, so no link reaches anything else of the checkout.
func stageLocalContext(w workdir, root, id string) (string, error) {
	ctx := filepath.Join(string(w), "context", id)
	if err := os.RemoveAll(ctx); err != nil {
		return "", err
	}
	// From the commit, not the working tree: the input tag hashes HEAD's trees, so an ignored file must not slip in.
	var paths []string
	for _, rel := range []string{"modules/" + id, "packs/modules/" + id} {
		if dirExists(filepath.Join(root, filepath.FromSlash(rel))) {
			paths = append(paths, "./"+rel)
		}
	}
	cmd := exec.Command("git", append([]string{"archive", "--format=tar", "HEAD", "--"}, paths...)...)
	cmd.Dir, cmd.Env, cmd.Stderr = root, childEnv(), os.Stderr
	out, err := cmd.StdoutPipe()
	if err != nil {
		return "", err
	}
	if err := cmd.Start(); err != nil {
		return "", err
	}
	if err := untarRegular(tar.NewReader(out), ctx); err != nil {
		_ = cmd.Wait()
		return "", err
	}
	return ctx, cmd.Wait()
}

// headTime is the commit time of a clone's HEAD, in Unix seconds.
func headTime(dir string) (string, error) {
	return runGit(dir, "", "log", "-1", "--format=%ct")
}

func checkModuleJSON(tree, id string) error {
	raw, err := os.ReadFile(filepath.Join(tree, "module.json"))
	if err != nil {
		return err
	}
	var m struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(raw, &m); err != nil {
		return fmt.Errorf("%s module.json: %w", id, err)
	}
	if m.ID != id {
		return fmt.Errorf("%s's image declares module.json id %q", id, m.ID)
	}
	return nil
}

// errStale is a build whose committed values differ from what the pinned sources produce.
var errStale = errors.New("is stale: run poseidon-build update and commit it, or let the workflow's refresh commit it")

func checkFresh(p plan, valuesFile string) error {
	have, err := os.ReadFile(valuesFile)
	if err != nil || !bytes.Equal(have, p.values) {
		return fmt.Errorf("%s %w", valuesFile, errStale)
	}
	return nil
}

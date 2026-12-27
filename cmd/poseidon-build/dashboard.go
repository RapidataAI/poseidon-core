package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"golang.org/x/mod/semver"
)

// The dashboard is one npm workspace staged under gen/web: core's frontend as dashboard/, each source's packed
// files as src-<i>/. A package the sources name by core's or a source's package name resolves to that workspace
// package, never a registry, and the lockfile committed beside the values pins everything else.

const (
	dashboardPackage = "@poseidon/dashboard"
	dashboardLock    = "poseidon.dashboard-lock.json"
	npmRegistry      = "https://registry.npmjs.org/"
)

// lockPath is the dashboard lockfile, committed beside the generated values.
func lockPath(valuesFile string) string {
	return filepath.Join(filepath.Dir(valuesFile), dashboardLock)
}

// workspace is a staged dashboard: its directory and, per source index, the package name its modules enter by.
type workspace struct {
	dir   string
	names map[int]string
}

// stageWorkspace writes gen/web from core's frontend and every source with a package.json. It runs no package
// script: npm pack runs with --ignore-scripts, so refresh may stage from the sources too.
func stageWorkspace(w workdir, c Config, sources []goModule) (workspace, error) {
	ws := workspace{dir: filepath.Join(w.gen(), "web"), names: map[int]string{}}
	if err := os.RemoveAll(ws.dir); err != nil {
		return ws, err
	}
	dash := filepath.Join(ws.dir, "dashboard")
	if err := copyTreeSkipping(filepath.Join(w.core(), "frontend"), dash, "node_modules"); err != nil {
		return ws, err
	}
	members := []string{"dashboard"}
	versions := map[string]string{dashboardPackage: npmVersion(c.Core.Version)}
	dirs := map[string]string{dashboardPackage: dash}
	for i, src := range sources {
		if !fileExists(filepath.Join(src.Dir, "package.json")) {
			continue
		}
		dir := filepath.Join(ws.dir, fmt.Sprintf("src-%d", i))
		if own, err := readManifest(filepath.Join(src.Dir, "package.json")); err != nil {
			return ws, err
		} else if v, _ := own["version"].(string); v == "" {
			return ws, fmt.Errorf("%s/package.json needs a version, any one: npm pack refuses a package without, "+
				"and the build stamps the ref over it", src.Dir)
		}
		if err := packInto(src.Dir, dir); err != nil {
			return ws, err
		}
		pkg, err := readManifest(filepath.Join(dir, "package.json"))
		if err != nil {
			return ws, err
		}
		name, _ := pkg["name"].(string)
		if name == "" || versions[name] != "" {
			return ws, fmt.Errorf("%s/package.json: name %q is missing or taken by core or another source", src.Dir, name)
		}
		versions[name] = npmVersion(c.Sources[i].Ref)
		dirs[name] = dir
		ws.names[i] = name
		members = append(members, filepath.Base(dir))
	}
	overrides := map[string]any{}
	for name, dir := range dirs {
		file := filepath.Join(dir, "package.json")
		pkg, err := readManifest(file)
		if err != nil {
			return ws, err
		}
		if err := stampManifest(pkg, name == dashboardPackage, versions[name], versions); err != nil {
			return ws, fmt.Errorf("%s: %w", name, err)
		}
		if err := mergeOverrides(overrides, pkg, slices.Collect(maps.Keys(versions))); err != nil {
			return ws, fmt.Errorf("%s: %w", name, err)
		}
		delete(pkg, "overrides")
		if err := writeManifest(file, pkg); err != nil {
			return ws, err
		}
	}
	slices.Sort(members[1:])
	root := map[string]any{"name": "poseidon-build-dashboard", "private": true, "workspaces": members}
	if len(overrides) > 0 {
		root["overrides"] = overrides
	}
	if err := writeManifest(filepath.Join(ws.dir, "package.json"), root); err != nil {
		return ws, err
	}
	return ws, os.WriteFile(filepath.Join(ws.dir, ".npmrc"), []byte("registry="+npmRegistry+"\n"), 0o644)
}

// npmVersion is a ref as a package version: a release tag without its v, anything else 0.0.0-local.
func npmVersion(ref string) string {
	if semver.IsValid(ref) && semver.Canonical(ref) == strings.TrimSuffix(ref, semver.Build(ref)) {
		return strings.TrimPrefix(semver.Canonical(ref), "v")
	}
	return "0.0.0-local"
}

var dependencyFields = []string{"dependencies", "peerDependencies", "optionalDependencies"}

// stampManifest sets a workspace package's version, points every dependency on a workspace package at it and
// refuses any other dependency that is not a registry version. A source keeps only what its modules run with;
// core's dashboard keeps its devDependencies, the build's own toolchain.
func stampManifest(pkg map[string]any, isCore bool, version string, workspace map[string]string) error {
	pkg["version"] = version
	delete(pkg, "scripts")
	delete(pkg, "workspaces")
	fields := dependencyFields
	if isCore {
		fields = append(slices.Clone(fields), "devDependencies")
	} else {
		delete(pkg, "devDependencies")
	}
	for _, field := range fields {
		deps, _ := pkg[field].(map[string]any)
		for name, spec := range deps {
			s, _ := spec.(string)
			want, isMember := workspace[name]
			if alias, ok := strings.CutPrefix(s, "npm:"); ok && !isMember {
				at := strings.LastIndex(alias, "@")
				if at > 0 && inWorkspaceScope(alias[:at], slices.Collect(maps.Keys(workspace))) {
					return fmt.Errorf("%s %s aliases the workspace package %s: depend on it under its own name",
						field, name, alias[:at])
				}
			}
			switch {
			case isMember:
				have, alias := s, false
				if a, ok := strings.CutPrefix(s, "npm:"); ok {
					at := strings.LastIndex(a, "@")
					if at <= 0 {
						return fmt.Errorf("%s %s aliases %s, which names no version", field, name, s)
					}
					have, alias = a[at+1:], true
				}
				// A pinned version must be the one compiled in, and an alias always pins one; a plain range (a
				// peer's >=) the workspace answers.
				v, exact := exactNpmVersion(have)
				if want != "0.0.0-local" && (exact && v != want || alias && !exact) {
					return fmt.Errorf("%s %s pins %s, but poseidon.yaml compiles in %s", field, name, s, want)
				}
				deps[name] = want
			case inWorkspaceScope(name, slices.Collect(maps.Keys(workspace))):
				return fmt.Errorf("%s %s is in a workspace package's scope but no workspace package", field, name)
			case isCore:
			case !registryRange(s):
				return fmt.Errorf("%s %s is %q: a source depends only on registry versions", field, name, s)
			}
		}
	}
	return nil
}

var (
	versionPart   = `(?:[0-9]+|[xX*])`
	identifiers   = `[0-9A-Za-z-]+(?:\.[0-9A-Za-z-]+)*`
	fullVersion   = `[0-9]+\.[0-9]+\.[0-9]+(?:-` + identifiers + `)?(?:\+` + identifiers + `)?`
	semverBody    = `(?:` + fullVersion + `|` + versionPart + `(?:\.` + versionPart + `){0,2})`
	rangeToken    = regexp.MustCompile(`^(?:\^|~|>=|<=|>|<|=)?v?` + semverBody + `$`)
	operatorSpace = regexp.MustCompile(`(>=|<=|>|<|=|\^|~)\s+`)
	exactVersion  = regexp.MustCompile(`^=?v?([0-9]+\.[0-9]+\.[0-9]+(?:-` + identifiers + `)?)(?:\+` + identifiers + `)?$`)
)

// registryRange reports whether spec is an npm semver range, which npm resolves from the registry: never a URL,
// git, path, alias or dist-tag.
func registryRange(spec string) bool {
	if strings.TrimSpace(spec) == "" {
		return false
	}
	spec = operatorSpace.ReplaceAllString(spec, "$1")
	for alt := range strings.SplitSeq(spec, "||") {
		fields := strings.Fields(alt)
		if len(fields) == 0 {
			return false
		}
		for i, f := range fields {
			if f == "-" && i > 0 && i < len(fields)-1 {
				continue
			}
			if !rangeToken.MatchString(f) {
				return false
			}
		}
	}
	return true
}

// exactNpmVersion is the version an exact spec (=1.2.3, v1.2.3, 1.2.3+build) names, without build metadata.
func exactNpmVersion(spec string) (string, bool) {
	m := exactVersion.FindStringSubmatch(operatorSpace.ReplaceAllString(strings.TrimSpace(spec), "$1"))
	if m == nil {
		return "", false
	}
	return m[1], true
}

// mergeOverrides adds a package's overrides to the workspace root's, where npm reads them, with each $name
// resolved to the spec the package itself depends on.
func mergeOverrides(into map[string]any, pkg map[string]any, members []string) error {
	own, _ := pkg["overrides"].(map[string]any)
	resolve := func(spec string) (string, error) {
		name, ok := strings.CutPrefix(spec, "$")
		if !ok {
			return spec, nil
		}
		for _, field := range append(slices.Clone(dependencyFields), "devDependencies") {
			if deps, _ := pkg[field].(map[string]any); deps != nil {
				if s, ok := deps[name].(string); ok {
					return s, nil
				}
			}
		}
		return "", fmt.Errorf("override %s names no dependency of the package", spec)
	}
	var merge func(dst, src map[string]any, at string) error
	merge = func(dst, src map[string]any, at string) error {
		for k, v := range src {
			if inWorkspaceScope(k, members) {
				return fmt.Errorf("override %s%s names a workspace package, which no override may replace", at, k)
			}
			switch v := v.(type) {
			case string:
				spec, err := resolve(v)
				if err != nil {
					return err
				}
				if !registryRange(spec) {
					return fmt.Errorf("override %s%s is %q: overrides name registry versions only", at, k, spec)
				}
				if have, ok := dst[k]; ok && have != spec {
					return fmt.Errorf("override %s%s is %v in another package and %s here", at, k, have, spec)
				}
				dst[k] = spec
			case map[string]any:
				sub, ok := dst[k].(map[string]any)
				if !ok {
					if _, taken := dst[k]; taken {
						return fmt.Errorf("override %s%s is a version in another package and nested here", at, k)
					}
					sub = map[string]any{}
					dst[k] = sub
				}
				if err := merge(sub, v, at+k+"."); err != nil {
					return err
				}
			}
		}
		return nil
	}
	return merge(into, own, "")
}

// packInto writes what `npm pack` ships of the package in src into dir, without running its scripts.
func packInto(src, dir string) error {
	tmp, err := os.MkdirTemp("", "poseidon-build-pack-")
	if err != nil {
		return err
	}
	defer func() { _ = os.RemoveAll(tmp) }()
	cmd := npm(src, "pack", "--ignore-scripts", "--json", "--pack-destination", tmp)
	var out bytes.Buffer
	cmd.Stdout = &out
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("npm pack %s: %w", src, err)
	}
	var packed []struct {
		Filename string `json:"filename"`
	}
	if err := json.Unmarshal(out.Bytes(), &packed); err != nil || len(packed) != 1 {
		return fmt.Errorf("npm pack %s printed no single package: %v", src, err)
	}
	f, err := os.Open(filepath.Join(tmp, filepath.Base(packed[0].Filename)))
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	gz, err := gzip.NewReader(f)
	if err != nil {
		return err
	}
	return untarPackage(tar.NewReader(gz), dir)
}

// untarRegular writes a tar stream's regular files into dir, refusing any entry that would land outside it.
func untarRegular(tr *tar.Reader, dir string) error {
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
		rel := filepath.ToSlash(filepath.Clean(h.Name))
		if h.Typeflag != tar.TypeReg || rel == ".." || strings.HasPrefix(rel, "../") || filepath.IsAbs(rel) {
			continue
		}
		mode := os.FileMode(0o644)
		if h.Mode&0o111 != 0 {
			mode = 0o755
		}
		if err := writeFile(filepath.Join(dir, filepath.FromSlash(rel)), tr, mode); err != nil {
			return err
		}
	}
}

// untarPackage writes a package tarball's package/ tree into dir, regular files only.
func untarPackage(tr *tar.Reader, dir string) error {
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
		rel, ok := strings.CutPrefix(filepath.ToSlash(filepath.Clean(h.Name)), "package/")
		if !ok || rel == "" || strings.HasPrefix(rel, "../") || h.Typeflag != tar.TypeReg {
			continue
		}
		if err := writeFile(filepath.Join(dir, filepath.FromSlash(rel)), tr, 0o644); err != nil {
			return err
		}
	}
}

// copyTreeSkipping copies src into dst, leaving out every directory named skip.
func copyTreeSkipping(src, dst, skip string) error {
	return filepath.WalkDir(src, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() && d.Name() == skip {
			return filepath.SkipDir
		}
		rel, _ := filepath.Rel(src, p)
		to := filepath.Join(dst, rel)
		if d.IsDir() {
			return os.MkdirAll(to, 0o755)
		}
		if !d.Type().IsRegular() {
			return fmt.Errorf("%s: only regular files and directories are copied", p)
		}
		in, err := os.Open(p)
		if err != nil {
			return err
		}
		defer func() { _ = in.Close() }()
		return writeFile(to, in, 0o644)
	})
}

func readManifest(file string) (map[string]any, error) {
	raw, err := os.ReadFile(file)
	if err != nil {
		return nil, err
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		return nil, fmt.Errorf("%s: %w", file, err)
	}
	return m, nil
}

func writeManifest(file string, m map[string]any) error {
	raw, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(file, append(raw, '\n'), 0o644)
}

// lockWorkspace resolves the staged workspace's lockfile from the committed one, without installing anything or
// running a script, and returns it.
func lockWorkspace(ws workspace, committed string) ([]byte, error) {
	if raw, err := os.ReadFile(committed); err == nil {
		if err := os.WriteFile(filepath.Join(ws.dir, "package-lock.json"), raw, 0o644); err != nil {
			return nil, err
		}
	}
	install := npm(ws.dir, "install", "--package-lock-only", "--ignore-scripts", "--no-audit", "--no-fund")
	if err := install.Run(); err != nil {
		return nil, fmt.Errorf("npm install --package-lock-only: %w", err)
	}
	return os.ReadFile(filepath.Join(ws.dir, "package-lock.json"))
}

// checkLock refuses a lockfile that resolves a package anywhere but the npm registry, or without an integrity
// hash, or links to anything but a workspace member: refresh commits it from a job that holds a push token.
func checkLock(raw []byte, members, names []string) error {
	var lock struct {
		Packages map[string]struct {
			Resolved  string `json:"resolved"`
			Integrity string `json:"integrity"`
			Link      bool   `json:"link"`
			InBundle  bool   `json:"inBundle"`
			Name      string `json:"name"`
		} `json:"packages"`
	}
	if err := json.Unmarshal(raw, &lock); err != nil {
		return fmt.Errorf("%s: %w", dashboardLock, err)
	}
	var errs []error
	for key, p := range lock.Packages {
		if _, name, ok := strings.CutLast(key, "node_modules/"); ok && !p.Link && inWorkspaceScope(name, names) {
			errs = append(errs, fmt.Errorf("%s comes from a registry, but its name belongs to the workspace", key))
			continue
		}
		// A bundled dependency ships inside its parent's tarball, which the parent's integrity covers.
		if !strings.Contains(key, "node_modules/") || p.InBundle {
			continue
		}
		switch {
		case p.Link && !slices.Contains(members, p.Resolved):
			errs = append(errs, fmt.Errorf("%s links to %q, no workspace member", key, p.Resolved))
		case !p.Link && p.Resolved != "" && !resolvesItsName(key, p.Name, p.Resolved):
			errs = append(errs, fmt.Errorf("%s resolves to %q, another package's tarball", key, p.Resolved))
		case !p.Link && (!strings.HasPrefix(p.Resolved, npmRegistry) || p.Integrity == ""):
			errs = append(errs, fmt.Errorf("%s resolves to %q with integrity %q: only %s with an integrity", key,
				p.Resolved, p.Integrity, npmRegistry))
		}
	}
	return errors.Join(errs...)
}

// resolvesItsName reports whether a registry tarball URL (https://registry.npmjs.org/<name>/-/<file>.tgz) is the
// package its lockfile entry names: the entry's name for an alias, else its key's last node_modules/ segment.
func resolvesItsName(key, entryName, resolved string) bool {
	_, name, _ := strings.Cut(key[strings.LastIndex(key, "node_modules/"):], "node_modules/")
	if entryName != "" {
		name = entryName
	}
	path, ok := strings.CutPrefix(resolved, npmRegistry)
	if !ok {
		return true // refused below as another registry
	}
	pkg, _, ok := strings.Cut(path, "/-/")
	pkg = strings.ReplaceAll(strings.ReplaceAll(pkg, "%2f", "/"), "%2F", "/")
	return !ok || pkg == name
}

// packageNames are the workspace members' package names.
func (ws workspace) packageNames() []string {
	out := make([]string, 0, 1+len(ws.names))
	out = append(out, dashboardPackage)
	for _, n := range ws.names {
		out = append(out, n)
	}
	return out
}

// inWorkspaceScope reports whether name is a workspace member's, or sits in a member's npm scope: no such package
// may come from a registry, where anyone could publish it.
func inWorkspaceScope(name string, names []string) bool {
	for _, n := range names {
		scope, _, scoped := strings.Cut(n, "/")
		if name == n || scoped && strings.HasPrefix(n, "@") && strings.HasPrefix(name, scope+"/") {
			return true
		}
	}
	return false
}

// members are the workspace's member directories, as its lockfile names them.
func (ws workspace) members() []string {
	out := make([]string, 0, 1+len(ws.names))
	out = append(out, "dashboard")
	for i := range ws.names {
		out = append(out, fmt.Sprintf("src-%d", i))
	}
	return out
}

func npm(dir string, args ...string) *exec.Cmd {
	return command(dir, "npm", args...)
}

// buildDashboard installs the staged workspace from the committed lockfile and builds the dashboard into core's
// gateway/internal/web/dist, which the gateway embeds.
func buildDashboard(w workdir, p plan, ws workspace, lock string) error {
	raw, err := os.ReadFile(lock)
	if err != nil {
		return fmt.Errorf("%w (run poseidon-build update, or let the workflow's refresh write it)", err)
	}
	if err := checkLock(raw, ws.members(), ws.packageNames()); err != nil {
		return fmt.Errorf("%s: %w", lock, err)
	}
	if err := os.WriteFile(filepath.Join(ws.dir, "package-lock.json"), raw, 0o644); err != nil {
		return err
	}
	if err := npm(ws.dir, "ci", "--ignore-scripts", "--no-audit", "--no-fund").Run(); err != nil {
		return fmt.Errorf("npm ci against %s (stale? run poseidon-build update): %w", lock, err)
	}
	// The build job holds no credential, so install scripts (esbuild's) may run once the tree is fetched.
	if err := npm(ws.dir, "rebuild").Run(); err != nil {
		return err
	}
	dash := filepath.Join(ws.dir, "dashboard")
	raw, err = os.ReadFile(filepath.Join(dash, "vite.config.ts"))
	if err != nil {
		return err
	}
	var core []string
	for _, m := range coreWebModules.FindAllStringSubmatch(string(raw), -1) {
		core = append(core, m[1])
	}
	entries := map[string]string{}
	var ours []string
	for i, s := range p.selected {
		if !s.Web {
			continue
		}
		name, ok := ws.names[p.owner[i]]
		if !ok {
			return fmt.Errorf("module %s has a web/ but its source has no package.json", s.ID)
		}
		if slices.Contains(core, s.ID) {
			return fmt.Errorf("module %s's dashboard collides with core's src/modules/%s", s.ID, s.ID)
		}
		entries[s.ID] = name + "/modules/" + s.ID
		ours = append(ours, s.ID)
	}
	var orders [][]string
	var after [][2]string
	for _, src := range p.sources {
		o, a, err := sourceOrder(src.Dir)
		if err != nil {
			return err
		}
		orders = append(orders, o)
		after = append(after, a...)
	}
	ids, err := dashboardOrder(core, ours, orders, after)
	if err != nil {
		return err
	}
	out, err := filepath.Abs(filepath.Join(w.core(), "gateway", "internal", "web", "dist"))
	if err != nil {
		return err
	}
	var cfg strings.Builder
	cfg.WriteString("// Generated by poseidon-build from poseidon.yaml. DO NOT EDIT.\n" +
		"import { defineConfig } from 'vite'\nimport { buildDashboardConfig } from './vite-config.ts'\n\nconst MODULES = [\n")
	for _, id := range ids {
		entry, ok := entries[id]
		if !ok {
			entry = "./src/modules/" + id
		}
		fmt.Fprintf(&cfg, "  %q,\n", entry)
	}
	// One React for core and every source, whatever a source's own range resolved to.
	fmt.Fprintf(&cfg, "]\n\nconst config = buildDashboardConfig(MODULES, %q)\n"+
		"export default defineConfig({ ...config, resolve: { ...config.resolve, "+
		"dedupe: [...(config.resolve?.dedupe ?? []), 'react', 'react-dom'] } })\n", out)
	if err := os.WriteFile(filepath.Join(dash, "vite.poseidon-build.config.ts"), []byte(cfg.String()), 0o644); err != nil {
		return err
	}
	return command(dash, "npx", "vite", "build", "--config", "vite.poseidon-build.config.ts").Run()
}

const quotedID = `(?:'([a-z0-9-]+)'|"([a-z0-9-]+)")`

var (
	coreWebModules = regexp.MustCompile(`'\./src/modules/([a-z0-9-]+)'`)
	exportOrder    = regexp.MustCompile(`(?s)export const ORDER\s*(?::[^=]*)?=\s*\[(.*?)\]`)
	exportAfter    = regexp.MustCompile(`(?s)export const AFTER\s*(?::[^=]*)?=\s*\[((?:\s*\[[^\]]*\]\s*,?)*)\s*\]`)
	pairPattern    = `\[\s*` + quotedID + `\s*,\s*` + quotedID + `\s*,?\s*\]`
	afterPair      = regexp.MustCompile(pairPattern)
	afterList      = regexp.MustCompile(`^\s*(?:` + pairPattern + `\s*,\s*)*(?:` + pairPattern + `\s*,?\s*)?$`)
	quoted         = regexp.MustCompile(`'([a-z0-9-]+)'|"([a-z0-9-]+)"`)
	lineComment    = regexp.MustCompile(`(?m)//.*$`)
)

// sourceOrder is the ORDER a source's index.ts exports, the dashboard order its modules want, and its AFTER:
// [id, anchor] pairs, each placing a module right after another.
func sourceOrder(dir string) ([]string, [][2]string, error) {
	raw, err := os.ReadFile(filepath.Join(dir, "index.ts"))
	if err != nil {
		return nil, nil, nil
	}
	raw = lineComment.ReplaceAll(raw, nil)
	var ids []string
	if m := exportOrder.FindSubmatch(raw); m != nil {
		for _, q := range quoted.FindAllSubmatch(m[1], -1) {
			ids = append(ids, string(q[1])+string(q[2]))
		}
	}
	var after [][2]string
	if m := exportAfter.FindSubmatch(raw); m != nil {
		for _, p := range afterPair.FindAllSubmatch(m[1], -1) {
			after = append(after, [2]string{string(p[1]) + string(p[2]), string(p[3]) + string(p[4])})
		}
		if !afterList.Match(m[1]) {
			return nil, nil, fmt.Errorf("%s/index.ts: AFTER must be a list of comma-separated ['id', 'anchor'] pairs",
				dir)
		}
	} else if bytes.Contains(raw, []byte("export const AFTER")) {
		return nil, nil, fmt.Errorf("%s/index.ts: export AFTER as a literal array of ['id', 'anchor'] pairs", dir)
	}
	return ids, after, nil
}

// dashboardOrder places each source's ORDER first, then core's modules, then the remaining selected ones; then
// moves each AFTER id right after its anchor, in order. Both must be compiled in.
func dashboardOrder(core, ours []string, orders [][]string, after [][2]string) ([]string, error) {
	var out []string
	add := func(id string) {
		if (slices.Contains(core, id) || slices.Contains(ours, id)) && !slices.Contains(out, id) {
			out = append(out, id)
		}
	}
	for _, o := range orders {
		for _, id := range o {
			add(id)
		}
	}
	for _, id := range core {
		add(id)
	}
	for _, id := range ours {
		add(id)
	}
	for _, p := range after {
		id, anchor := p[0], p[1]
		at := slices.Index(out, id)
		switch {
		case id == anchor:
			return nil, fmt.Errorf("index.ts places %s after itself", id)
		case at < 0:
			continue // a source may place a module this deployment does not select
		case !slices.Contains(out, anchor):
			return nil, fmt.Errorf("index.ts places %s after %s, which is no compiled-in dashboard module", id, anchor)
		}
		out = slices.Delete(out, at, at+1)
		to := slices.Index(out, anchor) + 1
		out = slices.Insert(out, to, id)
	}
	return out, nil
}

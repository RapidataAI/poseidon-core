package main

import (
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"golang.org/x/mod/semver"
	"gopkg.in/yaml.v3"
)

const coreModule = "github.com/RapidataAI/poseidon-core"

// updateRequest is one `update`: the releases asked for and the files beside poseidon.yaml that pin them too.
type updateRequest struct {
	file, valuesFile string
	core             string            // the core release asked for; "" keeps the pinned one
	sources          map[string]string // git URL → the release asked for
	orgImage         string            // a Dockerfile naming core's poseidon-os
	npmDir           string            // a directory whose package.json pins core's and the sources' packages
	pinsOnly         bool              // stop before the probe, the first step that runs a module's code
	bare             bool              // write poseidon.yaml's and the org image's pins, resolving no dependency
}

func (u *updateRequest) addSource(arg string) error {
	url, version, ok := strings.CutLast(arg, "=")
	if !ok {
		return fmt.Errorf("%q is not url=vX.Y.Z", arg)
	}
	u.sources[url] = version
	return nil
}

// run writes every pin of the releases asked for (else re-pins the versions poseidon.yaml has), then the dashboard
// lockfile and the generated values. A failure leaves every file as it was. The tokens go to its own git, go get
// and npm commands only.
func (u updateRequest) run(w workdir) (err error) {
	c, err := readConfig(u.file, false)
	if err != nil {
		return err
	}
	restore, err := snapshotFiles(u.writes(c)...)
	if err != nil {
		return err
	}
	defer func() {
		if err != nil {
			err = errors.Join(err, restore())
			return
		}
		fmt.Fprintf(os.Stderr, "pinned core %s (%s)\n", c.Core.Version, c.Core.Commit)
	}()
	if c, err = u.moveVersions(c); err != nil {
		return err
	}
	if c, err = resolveCommits(c); err != nil {
		return err
	}
	if !u.bare {
		if err := fetchAll(w, c); err != nil {
			return err
		}
		if _, _, err := checkedModules(w, c); err != nil {
			return err
		}
	}
	if err := writePins(u.file, c); err != nil {
		return err
	}
	if u.orgImage != "" {
		if err := pinOrgImage(u.orgImage, c.Core.Version); err != nil {
			return err
		}
	}
	if u.bare {
		return nil
	}
	if u.npmDir != "" {
		if err := pinNpm(w, c, u.npmDir); err != nil {
			return err
		}
	}
	// The lockfile first: a hashed tag covers it, so the values are written from the config that reads it.
	if err := writeLock(w, c, lockPath(u.valuesFile)); err != nil {
		return err
	}
	if u.pinsOnly {
		return nil
	}
	if c, err = readConfig(u.file, true); err != nil {
		return err
	}
	p, err := planBuild(w, c)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(u.valuesFile), 0o755); err != nil {
		return err
	}
	return os.WriteFile(u.valuesFile, p.values, 0o644)
}

// writes are the files run may change.
func (u updateRequest) writes(c Config) []string {
	files := []string{u.file}
	if u.orgImage != "" {
		files = append(files, u.orgImage)
	}
	if u.bare {
		return files
	}
	files = append(files, u.valuesFile, lockPath(u.valuesFile))
	for _, s := range c.Sources {
		if s.Local != "" {
			files = append(files, filepath.Join(s.dir, "go.mod"), filepath.Join(s.dir, "go.sum"))
		}
	}
	if u.npmDir != "" {
		for _, name := range []string{"package.json", "package-lock.json", "npm-shrinkwrap.json"} {
			files = append(files, filepath.Join(u.npmDir, name))
		}
	}
	return files
}

// snapshotFiles reads files and returns what puts them back: their bytes, or their absence.
func snapshotFiles(files ...string) (restore func() error, err error) {
	was := map[string][]byte{}
	for _, f := range files {
		raw, err := os.ReadFile(f)
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return nil, err
		}
		was[f] = raw
	}
	return func() error {
		var errs []error
		for f, raw := range was {
			if raw == nil {
				if err := os.Remove(f); !errors.Is(err, fs.ErrNotExist) {
					errs = append(errs, err)
				}
				continue
			}
			errs = append(errs, os.WriteFile(f, raw, 0o644))
		}
		return errors.Join(errs...)
	}, nil
}

// moveVersions is c at the releases asked for. A local source's go.mod moves first, and the versions Go settles on
// are c's: an asked one it raised, or one it lowered, fails.
func (u updateRequest) moveVersions(c Config) (Config, error) {
	if u.core == "" && len(u.sources) == 0 {
		return c, nil
	}
	c.Sources = slices.Clone(c.Sources)
	asked := map[string]string{}
	local, module := "", map[int]string{}
	if u.core != "" {
		asked[coreModule], c.Core.Version = u.core, u.core
	}
	unknown := maps.Clone(u.sources)
	for i, s := range c.Sources {
		if s.Local != "" {
			local = s.dir
			continue
		}
		module[i] = path.Join(strings.TrimSuffix(strings.TrimPrefix(s.Git, "https://"), ".git"), s.Path)
		if v, ok := u.sources[s.Git]; ok {
			asked[module[i]], c.Sources[i].Ref = v, v
			delete(unknown, s.Git)
		}
	}
	for url := range unknown {
		return c, fmt.Errorf("-source %s: %s builds nothing from it", url, u.file)
	}
	for m, v := range asked {
		if !isRelease(v) {
			return c, fmt.Errorf("%s: %q is not a release tag like v0.1.101", m, v)
		}
	}
	if local == "" || u.bare {
		return c, nil
	}
	settled, err := settleGoMod(local, asked, append(slices.Collect(maps.Values(module)), coreModule))
	if err != nil {
		return c, err
	}
	if v := settled[coreModule]; v != "" {
		c.Core.Version = v
	}
	for i, m := range module {
		if v := settled[m]; v != "" && semver.IsValid(c.Sources[i].Ref) {
			c.Sources[i].Ref = v
		}
	}
	return c, nil
}

func isRelease(v string) bool {
	return semver.IsValid(v) && semver.Canonical(v) == v && semver.Prerelease(v) == ""
}

// settleGoMod moves dir's go.mod to the asked versions of what it requires and returns its requirements afterwards.
// all are the modules the read token is for.
func settleGoMod(dir string, asked map[string]string, all []string) (map[string]string, error) {
	before, err := readGoModule(dir)
	if err != nil {
		return nil, err
	}
	get := []string{"get"}
	for m, v := range asked {
		if before.Requires[m] != "" {
			get = append(get, m+"@"+v)
		}
	}
	if len(get) == 1 {
		return before.Requires, nil
	}
	slices.Sort(get[1:])
	for _, args := range [][]string{get, {"mod", "tidy"}} {
		if _, err := goCmd(dir, goGetEnv(all), args...); err != nil {
			return nil, errors.New(redact(err.Error()))
		}
	}
	after, err := readGoModule(dir)
	if err != nil {
		return nil, err
	}
	for m, was := range before.Requires {
		got, want := after.Requires[m], asked[m]
		switch {
		case want != "" && got != want:
			return nil, fmt.Errorf("asked for %s %s, but the requirements settle on %s", m, want, got)
		case want == "" && got != "" && semver.Compare(got, was) < 0:
			return nil, fmt.Errorf("the versions asked for lower %s from %s to %s; name its version too", m, was, got)
		}
	}
	return after.Requires, nil
}

// goGetEnv hands go get's own git the read token, as settings in its environment alone. With a token the modules
// may be private, so unless GOPRIVATE is set neither the proxy nor the checksum database hears of them.
func goGetEnv(modules []string) []string {
	n, _ := strconv.Atoi(os.Getenv("GIT_CONFIG_COUNT"))
	var env []string
	if os.Getenv(envGitToken) != "" && os.Getenv("GOPRIVATE") == "" {
		env = append(env, "GOPRIVATE="+strings.Join(modules, ","))
	}
	for _, h := range gitAuth() {
		env = append(env, fmt.Sprintf("GIT_CONFIG_KEY_%d=%s", n, h.key), fmt.Sprintf("GIT_CONFIG_VALUE_%d=%s", n, h.value))
		n++
	}
	return append(env, fmt.Sprintf("GIT_CONFIG_COUNT=%d", n), "GIT_TERMINAL_PROMPT=0")
}

// resolveCommits is c with every version's commit as its repository names it now.
func resolveCommits(c Config) (Config, error) {
	var err error
	if localCore != "" {
		c.Core.Commit, err = headCommit(localCore)
	} else {
		c.Core.Commit, _, err = resolveRef(coreRepo(), c.Core.Version)
	}
	if err != nil {
		return c, err
	}
	c.Sources = slices.Clone(c.Sources)
	for i, s := range c.Sources {
		if s.Local == "" {
			if c.Sources[i].Commit, _, err = resolveRef(s.Git, s.Ref); err != nil {
				return c, err
			}
		}
	}
	return c, nil
}

// yamlEdit replaces old at a scalar's position by text, or with old "" inserts text there as a line of its own.
type yamlEdit struct {
	line, column int
	old, text    string
}

// writePins writes c's versions, refs and commits into file, touching only those lines: a deployment's code owners
// check may admit no other change of the build file.
func writePins(file string, c Config) error {
	raw, err := os.ReadFile(file)
	if err != nil {
		return err
	}
	var doc yaml.Node
	if err := yaml.Unmarshal(raw, &doc); err != nil || len(doc.Content) == 0 {
		return fmt.Errorf("%s: %v", file, err)
	}
	root := doc.Content[0]
	edits, err := pinEdits(mappingValue(root, "core"), "version", c.Core.Version, c.Core.Commit)
	if err != nil {
		return fmt.Errorf("%s: core: %w", file, err)
	}
	for i, s := range c.Sources {
		if s.Local != "" {
			continue
		}
		more, err := pinEdits(mappingValue(root, "sources").Content[i], "ref", s.Ref, s.Commit)
		if err != nil {
			return fmt.Errorf("%s: sources[%d]: %w", file, i, err)
		}
		edits = append(edits, more...)
	}
	lines := strings.Split(string(raw), "\n")
	// Bottom up, so an inserted line moves no position still to be edited.
	slices.SortFunc(edits, func(a, b yamlEdit) int { return b.line - a.line })
	for _, e := range edits {
		if e.old == "" {
			lines = slices.Insert(lines, e.line, strings.Repeat(" ", e.column-1)+e.text)
			continue
		}
		at := &lines[e.line-1]
		if e.column > len(*at) || !strings.HasPrefix((*at)[e.column-1:], e.old) {
			return fmt.Errorf("%s:%d: write %s as a plain value", file, e.line, e.old)
		}
		*at = (*at)[:e.column-1] + e.text + (*at)[e.column-1+len(e.old):]
	}
	return os.WriteFile(file, []byte(strings.Join(lines, "\n")), 0o644)
}

// pinEdits are the edits that set m's version key and the commit beside it.
func pinEdits(m *yaml.Node, key, version, commit string) ([]yamlEdit, error) {
	v := mappingValue(m, key)
	if v == nil || m.Style&yaml.FlowStyle != 0 {
		return nil, fmt.Errorf("write %s on a line of its own", key)
	}
	var edits []yamlEdit
	set := func(n *yaml.Node, text string) {
		if n.Value != text {
			edits = append(edits, yamlEdit{n.Line, n.Column, n.Value, text})
		}
	}
	set(v, version)
	if have := mappingValue(m, "commit"); have != nil {
		if have.Value == "" {
			return nil, errors.New("commit is empty; delete the line")
		}
		set(have, commit)
	} else {
		edits = append(edits, yamlEdit{line: v.Line, column: m.Column, text: "commit: " + commit})
	}
	return edits, nil
}

func mappingValue(m *yaml.Node, key string) *yaml.Node {
	if m == nil || m.Kind != yaml.MappingNode {
		return nil
	}
	for i := 0; i+1 < len(m.Content); i += 2 {
		if m.Content[i].Value == key {
			return m.Content[i+1]
		}
	}
	return nil
}

// pinOrgImage moves every poseidon-os release the org image's Dockerfile names to core's.
func pinOrgImage(dockerfile, core string) error {
	raw, err := os.ReadFile(dockerfile)
	if err != nil {
		return err
	}
	out := osImageTag.ReplaceAllStringFunc(string(raw), func(ref string) string {
		return ref[:strings.LastIndex(ref, ":")+1] + core
	})
	if err := os.WriteFile(dockerfile, []byte(out), 0o644); err != nil {
		return err
	}
	return checkOrgImage(dockerfile, core)
}

// pinNpm moves dir's package.json to the npm version of each package the build compiles in, under the package's own
// name or an npm: alias, then its lockfile, running no package script.
func pinNpm(w workdir, c Config, dir string) error {
	versions := map[string]string{dashboardPackage: npmVersion(c.Core.Version)}
	for _, s := range c.Sources {
		file := filepath.Join(w.modRoot(s), "package.json")
		if s.Local != "" || !semver.IsValid(s.Ref) || !fileExists(file) {
			continue
		}
		pkg, err := readManifest(file)
		if err != nil {
			return err
		}
		if name, _ := pkg["name"].(string); name != "" {
			versions[name] = npmVersion(s.Ref)
		}
	}
	file := filepath.Join(dir, "package.json")
	raw, err := os.ReadFile(file)
	if err != nil {
		return err
	}
	out, found := movePins(string(raw), versions)
	if !found {
		return fmt.Errorf("%s pins none of the packages the build compiles in", file)
	}
	if err := os.WriteFile(file, []byte(out), 0o644); err != nil {
		return err
	}
	// --workspaces=false keeps npm to dir's own lockfile when a parent lists dir as a workspace.
	install := npm(dir, "install", "--package-lock-only", "--workspaces=false",
		"--ignore-scripts", "--no-audit", "--no-fund")
	if err := install.Run(); err != nil {
		return fmt.Errorf("npm install --package-lock-only in %s: %w", dir, err)
	}
	return nil
}

// movePins is a package.json with each pin of a package in versions moved, its formatting kept, and whether any was. An
// alias pins one version exactly, and so does =1.2.3 or v1.2.3; ^ and ~ stay, and any other range is not a pin.
func movePins(manifest string, versions map[string]string) (string, bool) {
	found := false
	for name, v := range versions {
		pin := regexp.MustCompile(`("` + regexp.QuoteMeta(name) + `"\s*:\s*")(?:(npm:@?[^"@]+@)[^"]*|([~^]?)\s*=?\s*v?` +
			fullVersion + `)"`)
		found = found || pin.MatchString(manifest)
		manifest = pin.ReplaceAllString(manifest, `${1}${2}${3}`+v+`"`)
	}
	return manifest, found
}

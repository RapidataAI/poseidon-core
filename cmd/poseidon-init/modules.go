package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/RapidataAI/poseidon-core/pkg/harness"
	"github.com/RapidataAI/poseidon-core/pkg/mcpspec"
)

// ModuleJSON is a module image's /module.json: what the module adds to the vessel it is mounted in.
type ModuleJSON struct {
	APIVersion int    `json:"apiVersion"`
	ID         string `json:"id"`
	// Path are directories put on PATH after the platform's bin; Env values may name ${MODULE}, the module's root.
	Path []string          `json:"path,omitempty"`
	Env  map[string]string `json:"env,omitempty"`
	MCP  []string          `json:"mcp,omitempty"` // mcp/<id>.yaml files, as a pack's
	// Hooks is {"hooks": {<canonical event>: [groups]}} (apiVersion 2); ${MODULE} is expanded.
	Hooks string `json:"hooks,omitempty"`
	Packs string `json:"packs,omitempty"` // skills/ and rules/, folded into the platform pack
	// Harnesses holds <harness id>/ directories (docs/design/harness-contract.md), found by discovery only.
	Harnesses string `json:"harnesses,omitempty"`
}

// ModuleDir is one mounted module and what its module.json declares, resolved under Root.
type ModuleDir struct {
	Root    string
	Spec    ModuleJSON
	Servers []mcpspec.Server
	Hooks   map[harness.Event][]hookGroup
	// UnknownHookEvents are hook keys this platform does not know: a vessel skips them, lint refuses them.
	UnknownHookEvents []string
	// HooksSkipped marks an apiVersion 1 module that names a hooks file: it loads, its hooks never run.
	HooksSkipped bool
	// HarnessIDs are the harness directories under Spec.Harnesses, in id order.
	HarnessIDs []string
}

// harnessIDsIn lists the harness directories in dir, inside module root: each an id with a harness.json, whose
// files all resolve inside the module. Only strict (lint) refuses a stray file or dotfile, which a boot skips.
func harnessIDsIn(root, dir string, strict bool) ([]string, error) {
	if !insideModule(root, dir) {
		return nil, fmt.Errorf("the directory resolves outside the module")
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	var ids []string
	for _, e := range entries {
		hdir := filepath.Join(dir, e.Name())
		// A symlinked directory counts as one (discovery follows it), so it is claimed and confined like the rest.
		if st, err := os.Stat(hdir); !strict && (err != nil || !st.IsDir() || strings.HasPrefix(e.Name(), ".")) {
			continue
		}
		if _, err := os.Stat(filepath.Join(hdir, "harness.json")); err != nil || !harnessIDRe.MatchString(e.Name()) {
			return nil, fmt.Errorf("%s is not a harness directory (an id with a harness.json)", e.Name())
		}
		files, err := os.ReadDir(hdir)
		if err != nil {
			return nil, err
		}
		for _, f := range append([]os.DirEntry{nil}, files...) {
			p := hdir
			if f != nil {
				p = filepath.Join(hdir, f.Name())
			}
			if !insideModule(root, p) {
				return nil, fmt.Errorf("%s: %s resolves outside the module", e.Name(), filepath.Base(p))
			}
		}
		ids = append(ids, e.Name())
	}
	return ids, nil
}

// insideModule reports whether path, symlinks resolved, sits inside the module at root.
func insideModule(root, path string) bool {
	r, err := filepath.EvalSymlinks(root)
	if err != nil {
		return false
	}
	p, err := filepath.EvalSymlinks(path)
	return err == nil && strings.HasPrefix(p, r+string(filepath.Separator))
}

// harnessesDir is the module's harness root, "" without one.
func (m ModuleDir) harnessesDir() string {
	if m.Spec.Harnesses == "" {
		return ""
	}
	return filepath.Join(m.Root, filepath.Clean(m.Spec.Harnesses))
}

// module.json apiVersions this platform reads: 2 keys hooks by canonical event; 1 declares no hooks, and a v1
// image that names a hooks file loads without them (doctor reports it, lint refuses it).
const (
	minModuleAPIVersion = 1
	maxModuleAPIVersion = 2
	// moduleHooksAPIVersion is the first that may declare hooks.
	moduleHooksAPIVersion = 2
)

var (
	envNameRe  = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
	moduleIDRe = regexp.MustCompile(`^[a-z][a-z0-9]*(-[a-z0-9]+)*$`)
)

// reservedModuleEnv are names a module may not set: the platform's, and those that change how every process
// loads, whom it trusts or where it connects.
func reservedModuleEnv(name string) bool {
	switch strings.ToUpper(name) {
	case "PATH", "HOME", "SHELL", "IFS", "BASH_ENV", "ENV", "PS4", "PROMPT_COMMAND", "MODULE",
		"NODE_OPTIONS", "NODE_EXTRA_CA_CERTS", "PYTHONPATH", "PYTHONSTARTUP", "CURL_CA_BUNDLE", "REQUESTS_CA_BUNDLE",
		"HTTP_PROXY", "HTTPS_PROXY", "ALL_PROXY", "NO_PROXY":
		return true
	}
	return slices.ContainsFunc([]string{"LD_", "POSEIDON_", "GIT_", "SSL_CERT_"}, func(p string) bool {
		return strings.HasPrefix(name, p)
	})
}

// scanModules reads every module under root that ids names (all of root's directories when ids is nil),
// refusing an unknown apiVersion and any bin, variable, MCP server or harness id two of them, or a module and
// the platform (platformBin, coreHarnesses), both claim.
func scanModules(root string, ids []string, platformBin, coreHarnesses string) ([]ModuleDir, error) {
	if ids == nil {
		entries, err := os.ReadDir(root)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return nil, err
		}
		for _, e := range entries {
			if e.IsDir() && !strings.HasPrefix(e.Name(), ".") {
				ids = append(ids, e.Name())
			}
		}
	}
	slices.Sort(ids)
	claims := map[string]string{}
	claim := func(kind, name, id string) error {
		key := kind + " " + name
		if other, ok := claims[key]; ok {
			return fmt.Errorf("module %s: %s %q is also %s's", id, kind, name, other)
		}
		claims[key] = id
		return nil
	}
	if entries, err := os.ReadDir(platformBin); err == nil {
		for _, e := range entries {
			claims["bin "+e.Name()] = "the platform"
		}
	}
	if entries, err := os.ReadDir(coreHarnesses); err == nil {
		for _, e := range entries {
			claims["harness "+e.Name()] = "the platform"
		}
	}
	var out []ModuleDir
	for _, id := range ids {
		m, err := readModule(filepath.Join(root, id), id)
		if err != nil {
			return nil, err
		}
		for _, dir := range m.Spec.Path {
			entries, err := os.ReadDir(filepath.Join(m.Root, dir))
			if err != nil {
				return nil, fmt.Errorf("module %s: path %s: %w", id, dir, err)
			}
			for _, e := range entries {
				if err := claim("bin", e.Name(), id); err != nil {
					return nil, err
				}
			}
		}
		for name := range m.Spec.Env {
			if err := claim("variable", name, id); err != nil {
				return nil, err
			}
		}
		for _, s := range m.Servers {
			if err := claim("MCP server", s.ID, id); err != nil {
				return nil, err
			}
		}
		for _, h := range m.HarnessIDs {
			if err := claim("harness", h, id); err != nil {
				return nil, err
			}
		}
		out = append(out, m)
	}
	return out, nil
}

// readModule parses dir/module.json strictly and loads the files it names.
func readModule(dir, id string) (ModuleDir, error) {
	m := ModuleDir{Root: dir}
	raw, err := os.ReadFile(filepath.Join(dir, "module.json"))
	if err != nil {
		return m, fmt.Errorf("module %s: %w", id, err)
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&m.Spec); err != nil {
		return m, fmt.Errorf("module %s: module.json: %w", id, err)
	}
	switch {
	case m.Spec.APIVersion < minModuleAPIVersion || m.Spec.APIVersion > maxModuleAPIVersion:
		return m, fmt.Errorf("module %s: module.json apiVersion %d, this platform reads %d to %d",
			id, m.Spec.APIVersion, minModuleAPIVersion, maxModuleAPIVersion)
	case m.Spec.ID != id:
		return m, fmt.Errorf("module %s: module.json names id %q", id, m.Spec.ID)
	case !moduleIDRe.MatchString(id):
		return m, fmt.Errorf("module %q: an id is lower-case words joined by -, as the Vessel CRD takes it", id)
	}
	rel := func(field, p string) (string, error) {
		c := filepath.Clean(p)
		// A ':', quote or line break would split or garble the PATH or harness-root list modules.env joins these into.
		if p == "" || filepath.IsAbs(c) || c == ".." || strings.HasPrefix(c, "../") || strings.ContainsAny(p, ":'\n\r") {
			return "", fmt.Errorf("module %s: %s %q is not a path inside the module", id, field, p)
		}
		return filepath.Join(dir, c), nil
	}
	for _, p := range m.Spec.Path {
		if _, err := rel("path", p); err != nil {
			return m, err
		}
	}
	if err := checkModuleEnv(id, m.Spec.Env); err != nil {
		return m, err
	}
	vars := map[string]string{"MODULE": dir}
	for _, f := range m.Spec.MCP {
		path, err := rel("mcp", f)
		if err != nil {
			return m, err
		}
		b, err := os.ReadFile(path)
		if err != nil {
			return m, fmt.Errorf("module %s: %w", id, err)
		}
		s, err := mcpspec.ParseLenient(strings.TrimSuffix(filepath.Base(f), filepath.Ext(f)), b)
		if err != nil {
			return m, fmt.Errorf("module %s: %w", id, err)
		}
		s.Pack = "module/" + id
		m.Servers = append(m.Servers, s.Expand(vars))
	}
	if m.Spec.Hooks != "" && m.Spec.APIVersion < moduleHooksAPIVersion {
		m.HooksSkipped = true
	} else if m.Spec.Hooks != "" {
		path, err := rel("hooks", m.Spec.Hooks)
		if err != nil {
			return m, err
		}
		b, err := os.ReadFile(path)
		if err != nil {
			return m, fmt.Errorf("module %s: %w", id, err)
		}
		b = bytes.ReplaceAll(b, []byte("${MODULE}"), []byte(dir))
		if m.Hooks, m.UnknownHookEvents, err = parseModuleHooks(b); err != nil {
			return m, fmt.Errorf("module %s: %s: %w", id, m.Spec.Hooks, err)
		}
	}
	if m.Spec.Packs != "" {
		if _, err := rel("packs", m.Spec.Packs); err != nil {
			return m, err
		}
	}
	if m.Spec.Harnesses != "" {
		hdir, err := rel("harnesses", m.Spec.Harnesses)
		if err != nil {
			return m, err
		}
		if m.HarnessIDs, err = harnessIDsIn(dir, hdir, false); err != nil {
			return m, fmt.Errorf("module %s: %s/%w", id, m.Spec.Harnesses, err)
		}
	}
	return m, nil
}

// checkModuleEnv refuses a name a module may not set, and a value over more than one line, which would forge
// a line of modules.env.
func checkModuleEnv(id string, env map[string]string) error {
	for name, v := range env {
		if !envNameRe.MatchString(name) || reservedModuleEnv(name) || strings.ContainsAny(v, "\n\r") {
			return fmt.Errorf("module %s: env may not set %q (or a value over more than one line)", id, name)
		}
	}
	return nil
}

// hookCommands are the commands a module's hooks run, each once.
func hookCommands(hooks map[harness.Event][]hookGroup) []string {
	var cmds []string
	for _, groups := range hooks {
		for _, g := range groups {
			for _, h := range g.Hooks {
				if h.Command != "" && !slices.Contains(cmds, h.Command) {
					cmds = append(cmds, h.Command)
				}
			}
		}
	}
	return cmds
}

// modulesEnv is modules.env's body: PATH with the platform's bin first, then each module's path in id order,
// then inherited, without repeats; where harnesses are looked up, core's first; then every module's variables
// with ${MODULE} expanded.
func modulesEnv(mods []ModuleDir, platformBin, coreHarnesses, inherited string) string {
	dirs := []string{platformBin}
	roots := []string{coreHarnesses}
	for _, m := range mods {
		for _, p := range m.Spec.Path {
			dirs = append(dirs, filepath.Join(m.Root, filepath.Clean(p)))
		}
		if h := m.harnessesDir(); h != "" {
			roots = append(roots, h)
		}
	}
	for d := range strings.SplitSeq(inherited, ":") {
		if d != "" && !slices.Contains(dirs, d) {
			dirs = append(dirs, d)
		}
	}
	var b strings.Builder
	fmt.Fprintf(&b, "export PATH=%s\n", shellQuote(strings.Join(dirs, ":")))
	fmt.Fprintf(&b, "export POSEIDON_HARNESS_ROOTS=%s\n", shellQuote(strings.Join(roots, ":")))
	for _, m := range mods {
		names := make([]string, 0, len(m.Spec.Env))
		for name := range m.Spec.Env {
			names = append(names, name)
		}
		slices.Sort(names)
		for _, name := range names {
			v := strings.ReplaceAll(m.Spec.Env[name], "${MODULE}", m.Root)
			fmt.Fprintf(&b, "export %s=%s\n", name, shellQuote(v))
		}
	}
	return b.String()
}

func shellQuote(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }

// modulesRoot is where the operator mounts module images, and mountedModuleIDs the ids it mounted there:
// nil (POSEIDON_MODULES unset, a local image) reads every directory.
func modulesRoot() string { return getenvDefault("POSEIDON_MODULES_ROOT", "/opt/poseidon-modules") }

func mountedModuleIDs() []string {
	raw, ok := os.LookupEnv("POSEIDON_MODULES")
	if !ok {
		return nil
	}
	ids := []string{}
	for id := range strings.SplitSeq(raw, ",") {
		if id = strings.TrimSpace(id); id != "" {
			ids = append(ids, id)
		}
	}
	return ids
}

func modulesEnvFile() string {
	return getenvDefault("POSEIDON_MODULES_ENV", "/run/poseidon/modules.env")
}

// loadModules scans this pod's mounted modules; bootAll swaps in one memoized scan for all its stages.
var loadModules = scanMountedModules

func scanMountedModules() ([]ModuleDir, error) {
	bin := getenvDefault("POSEIDON_BIN", "/opt/poseidon/bin")
	return scanModules(modulesRoot(), mountedModuleIDs(), bin, harnessesRoot())
}

// moduleExtrasOff reports a profiled vessel: no module hooks, and only the module MCP servers its profile names.
func moduleExtrasOff() bool { return os.Getenv("POSEIDON_VESSEL_PROFILE") != "" }

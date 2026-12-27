package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/RapidataAI/poseidon-core/pkg/harness"
	"github.com/RapidataAI/poseidon-core/pkg/mcpspec"
)

// moduleExtensionDirs are the directories other modules' code reads from every module (docs/adr/0005):
// each holds only executables.
var moduleExtensionDirs = []string{"pr-body.d", "prepare-commit-msg.d"}

// lintModule checks a module image's tree as its release CI builds it: module.json reads as poseidon-init
// would mount it, every MCP file and hooks file is one module.json declares, and every hook runs an
// executable the module ships (${MODULE}/…), so nothing runs in a vessel that review did not see declared.
func lintModule(dir string) error {
	raw, err := os.ReadFile(filepath.Join(dir, "module.json"))
	if err != nil {
		return err
	}
	var head struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(raw, &head); err != nil {
		return fmt.Errorf("module.json: %w", err)
	}
	m, err := readModule(dir, head.ID)
	if err != nil {
		return err
	}
	var errs []error
	for name := range platformCopySkip {
		if _, err := os.Lstat(filepath.Join(dir, name)); err == nil {
			errs = append(errs, fmt.Errorf("%s/: copy mode leaves a top-level %s out, so a module ships none", name, name))
		}
	}
	declared := map[string]bool{}
	for _, f := range append(slices.Clone(m.Spec.MCP), m.Spec.Hooks) {
		declared[filepath.Clean(f)] = true
	}
	for _, sub := range []string{"mcp", "hooks"} {
		_ = filepath.WalkDir(filepath.Join(dir, sub), func(p string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return nil
			}
			rel, _ := filepath.Rel(dir, p)
			ext := filepath.Ext(p)
			if (ext == ".yaml" || ext == ".yml" || ext == ".json") && !declared[rel] {
				errs = append(errs, fmt.Errorf("%s is not declared in module.json", rel))
			}
			return nil
		})
	}
	for _, f := range m.Spec.MCP {
		b, _ := os.ReadFile(filepath.Join(dir, filepath.Clean(f)))
		if _, err := mcpspec.Parse(strings.TrimSuffix(filepath.Base(f), filepath.Ext(f)), b); err != nil {
			errs = append(errs, err)
		}
	}
	if m.Spec.Hooks != "" {
		if m.Spec.APIVersion < moduleHooksAPIVersion {
			errs = append(errs, fmt.Errorf("module.json declares hooks: apiVersion %d keys them by canonical event",
				moduleHooksAPIVersion))
		}
		for _, key := range m.UnknownHookEvents {
			errs = append(errs, fmt.Errorf("%s: %q is no canonical event (%v)", m.Spec.Hooks, key, harness.Events()))
		}
		// The commands as written, before ${MODULE} is expanded.
		b, _ := os.ReadFile(filepath.Join(dir, filepath.Clean(m.Spec.Hooks)))
		hooks, _, _ := parseModuleHooks(b)
		errs = append(errs, lintHookGroups(m.Spec.Hooks, hooks)...)
		for _, cmd := range hookCommands(hooks) {
			if err := lintHookCommand(dir, cmd); err != nil {
				errs = append(errs, err)
			}
		}
	}
	errs = append(errs, lintLayout(dir, m)...)
	for _, id := range m.HarnessIDs {
		if err := harness.LintDir(filepath.Join(m.harnessesDir(), id)); err != nil {
			errs = append(errs, fmt.Errorf("%s/%s: %w", m.Spec.Harnesses, id, err))
		}
	}
	return errors.Join(errs...)
}

// lintLayout checks the directories module.json and the extension contract name: each path a directory, each
// extension entry an executable of the module's own, and packs holding only skills/ and rules/.
func lintLayout(dir string, m ModuleDir) []error {
	var errs []error
	if h := m.harnessesDir(); h != "" {
		if _, err := harnessIDsIn(dir, h, true); err != nil {
			errs = append(errs, fmt.Errorf("%s/%w", m.Spec.Harnesses, err))
		}
		// A released module ships its harness directories as directories: the walk below does not follow links.
		_ = filepath.WalkDir(h, func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				errs = append(errs, err)
				return nil
			}
			if d.Type()&fs.ModeSymlink != 0 && isDirPath(p) {
				rel, _ := filepath.Rel(dir, p)
				errs = append(errs, fmt.Errorf("%s is a linked directory", rel))
			}
			if !insideModule(dir, p) {
				rel, _ := filepath.Rel(dir, p)
				errs = append(errs, fmt.Errorf("%s resolves outside the module", rel))
			}
			return nil
		})
	}
	for _, p := range m.Spec.Path {
		if st, err := os.Stat(filepath.Join(dir, filepath.Clean(p))); err != nil || !st.IsDir() {
			errs = append(errs, fmt.Errorf("path %s is not a directory in the module", p))
		}
	}
	for _, ext := range moduleExtensionDirs {
		entries, err := os.ReadDir(filepath.Join(dir, ext))
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			errs = append(errs, err)
		}
		for _, e := range entries {
			if !executableIn(dir, filepath.Join(ext, e.Name())) {
				errs = append(errs, fmt.Errorf("%s/%s is not an executable", ext, e.Name()))
			}
		}
	}
	if m.Spec.Packs != "" {
		entries, err := os.ReadDir(filepath.Join(dir, filepath.Clean(m.Spec.Packs)))
		if err != nil {
			errs = append(errs, err)
		}
		for _, e := range entries {
			if !e.IsDir() || e.Name() != "skills" && e.Name() != "rules" {
				errs = append(errs, fmt.Errorf("%s/%s: a module's packs hold only skills/ and rules/", m.Spec.Packs, e.Name()))
			}
		}
	}
	return errs
}

// lintHookCommand refuses a hook that runs anything but an executable the module ships, named ${MODULE}/<path>.
func lintHookCommand(dir, cmd string) error {
	rel, ok := strings.CutPrefix(cmd, "${MODULE}/")
	c := filepath.Clean(rel)
	if !ok || !hookPathRe.MatchString(rel) || c == ".." || strings.HasPrefix(c, "../") {
		return fmt.Errorf("hook %q must run one of the module's files: ${MODULE}/<path>", cmd)
	}
	if !executableIn(dir, c) {
		return fmt.Errorf("hook %q: %s is not an executable in the module", cmd, rel)
	}
	return nil
}

var hookPathRe = regexp.MustCompile(`^[A-Za-z0-9._/-]+$`)

// isDirPath reports a directory at p, symlinks followed.
func isDirPath(p string) bool {
	st, err := os.Stat(p)
	return err == nil && st.IsDir()
}

// executableIn reports an executable regular file at rel inside dir, symlinks resolved and still inside dir.
func executableIn(dir, rel string) bool {
	path := filepath.Join(dir, rel)
	if !insideModule(dir, path) {
		return false
	}
	st, err := os.Stat(path)
	return err == nil && st.Mode().IsRegular() && st.Mode()&0o111 != 0
}

func runLintModule(args []string) int {
	if len(args) == 0 {
		fmt.Fprintln(os.Stderr, "usage: poseidon-init lint-module <module image root>...")
		return 2
	}
	code := 0
	for _, dir := range args {
		if err := lintModule(dir); err != nil {
			fmt.Fprintf(os.Stderr, "lint-module %s:\n  %s\n", dir, strings.ReplaceAll(err.Error(), "\n", "\n  "))
			code = 1
		}
	}
	return code
}

// lintHookGroups refuses a matcher that does not compile, which a vessel would treat as matching nothing, and a
// command hook without a command.
func lintHookGroups(file string, hooks map[harness.Event][]hookGroup) []error {
	var errs []error
	for _, event := range slices.Sorted(maps.Keys(hooks)) {
		for _, g := range hooks[event] {
			if g.Matcher != "" && g.Matcher != "*" {
				if _, err := regexp.Compile("^(?:" + g.Matcher + ")$"); err != nil {
					errs = append(errs, fmt.Errorf("%s: %s matcher %q: %w", file, event, g.Matcher, err))
				}
			}
			for _, h := range g.Hooks {
				if strings.TrimSpace(h.Command) == "" {
					errs = append(errs, fmt.Errorf("%s: %s has a hook without a command", file, event))
				}
			}
		}
	}
	return errs
}

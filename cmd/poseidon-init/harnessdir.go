package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"

	"github.com/RapidataAI/poseidon-core/pkg/harness"
	"github.com/RapidataAI/poseidon-core/pkg/mcpspec"
)

var harnessIDRe = regexp.MustCompile(`^[a-z][a-z0-9]*(-[a-z0-9]+)*$`)

// harnessesRoot is $P/harnesses: POSEIDON_HARNESSES_DIR, else beside this binary's bin/; "" when neither
// resolves, which callers treat as no harness installed.
func harnessesRoot() string {
	if d := os.Getenv("POSEIDON_HARNESSES_DIR"); d != "" {
		return d
	}
	exe, err := os.Executable()
	if err != nil {
		return ""
	}
	return filepath.Clean(filepath.Join(filepath.Dir(exe), "..", "harnesses"))
}

// harnessRoots are where harnesses are looked up, as vessel/poseidon-harness.sh finds them: core's root always
// first, then the modules' from POSEIDON_HARNESS_ROOTS, else the line doctor wrote into modules.env.
func harnessRoots() []string {
	raw := os.Getenv("POSEIDON_HARNESS_ROOTS")
	if raw == "" {
		b, _ := os.ReadFile(modulesEnvFile())
		for line := range strings.SplitSeq(string(b), "\n") {
			if v, ok := strings.CutPrefix(line, "export POSEIDON_HARNESS_ROOTS='"); ok {
				raw = strings.TrimSuffix(v, "'")
				break
			}
		}
	}
	core := harnessesRoot()
	roots := []string{core}
	for r := range strings.SplitSeq(raw, ":") {
		if r != "" && r != core {
			roots = append(roots, r)
		}
	}
	return roots
}

// findHarnessDir is the installed directory of harness id, or "" when there is none.
func findHarnessDir(id string) string {
	if !harnessIDRe.MatchString(id) {
		return ""
	}
	for _, root := range harnessRoots() {
		if root == "" {
			continue
		}
		dir := filepath.Join(root, id)
		if _, err := os.Stat(filepath.Join(dir, harness.ManifestFile)); err == nil {
			return dir
		}
	}
	return ""
}

// readHarnessManifests parses every installed harness.json; a malformed one is skipped with a warning, as only
// the running harness's must read (bootAll).
func readHarnessManifests() []harness.Manifest {
	var paths []string
	for _, root := range harnessRoots() {
		entries, _ := os.ReadDir(root)
		for _, e := range entries {
			if p := filepath.Join(root, e.Name(), "harness.json"); harnessIDRe.MatchString(e.Name()) && isFile(p) {
				paths = append(paths, p)
			}
		}
	}
	out := make([]harness.Manifest, 0, len(paths))
	for _, p := range paths {
		m, err := harness.ReadManifest(filepath.Dir(p))
		if err != nil {
			slog.Warn("poseidon-init: harness.json unreadable; skipped", "path", p, "error", err)
			continue
		}
		out = append(out, m)
	}
	return out
}

func isFile(p string) bool {
	st, err := os.Stat(p)
	return err == nil && st.Mode().IsRegular()
}

// authFilesRecord keeps, on the PVC, every authFiles glob a harness installed on this vessel ever declared, so a
// harness whose module is switched off by the next owner change still has its login wiped.
const authFilesRecord = ".poseidon/harness-auth-files"

// recordHarnessAuthGlobs adds the installed harnesses' authFiles under DATA_DIR to the PVC's record, one per
// line, and returns those recorded plus every installed one: boot runs it on every start, so a harness seen once is
// wiped at any later owner change. $HOME (~/) globs are never recorded: $HOME is the pod's own, gone with it.
func recordHarnessAuthGlobs(dataDir string) []string {
	dir := filepath.Join(dataDir, ".poseidon")
	path := filepath.Join(dir, authFilesRecord[len(".poseidon/"):])
	local := func(g string) bool {
		return g != "" && !strings.HasPrefix(g, "~/") && filepath.IsLocal(g) && !strings.ContainsAny(g, "\n\r")
	}
	b, _ := os.ReadFile(path)
	recorded := slices.DeleteFunc(strings.Split(string(b), "\n"), func(g string) bool { return !local(g) })
	var installed []string
	for _, m := range readHarnessManifests() {
		installed = append(installed, m.AuthFiles...)
	}
	recorded = append(recorded, slices.DeleteFunc(slices.Clone(installed), func(g string) bool { return !local(g) })...)
	slices.Sort(recorded)
	recorded = slices.Compact(recorded)
	// Written beside the record and renamed over it, and only inside DATA_DIR, so a planted symlink is replaced.
	if os.MkdirAll(dir, 0o755) == nil && isUnderDir(dataDir, dir) {
		if tmp, err := os.CreateTemp(dir, ".harness-auth-files-"); err == nil {
			_, werr := tmp.WriteString(strings.Join(recorded, "\n") + "\n")
			if cerr := tmp.Close(); werr == nil && cerr == nil {
				_ = os.Rename(tmp.Name(), path)
			}
			_ = os.Remove(tmp.Name())
		}
	}
	globs := append(recorded, installed...)
	slices.Sort(globs)
	return slices.Compact(globs)
}

// resolveHarnessAuthFiles is every existing file matching one of globs (authFiles); an entry that is absolute
// or climbs out of its base is dropped.
func resolveHarnessAuthFiles(dataDir, home string, globs []string) []string {
	var out []string
	for _, f := range globs {
		base := dataDir
		if rest, ok := strings.CutPrefix(f, "~/"); ok {
			base, f = home, rest
		}
		if base == "" || !filepath.IsLocal(f) {
			continue
		}
		matches, _ := filepath.Glob(filepath.Join(base, f))
		for _, p := range matches {
			if isUnderDir(base, filepath.Dir(p)) {
				out = append(out, p)
			}
		}
	}
	return out
}

// isUnderDir reports whether dir, with symlinks resolved, is base or inside it, so a symlinked directory
// on the PVC cannot steer a delete outside it.
func isUnderDir(base, dir string) bool {
	realBase, err := filepath.EvalSymlinks(base)
	if err != nil {
		return false
	}
	realDir, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return false
	}
	rel, err := filepath.Rel(realBase, realDir)
	return err == nil && filepath.IsLocal(rel)
}

// harnessRendersContext reports whether harness id's harness.json sets rendersContext.
func harnessRendersContext(id string) bool {
	m, _ := runningHarnessManifest(id)
	return m.RendersContext
}

// runningHarnessManifest is harness id's harness.json; no directory is an empty manifest, an unreadable file an error.
func runningHarnessManifest(id string) (harness.Manifest, error) {
	dir := findHarnessDir(id)
	if dir == "" {
		return harness.Manifest{}, nil
	}
	return harness.ReadManifest(dir)
}

// runHarnessFieldCmd is `poseidon-init harness-field <id>|--all <key>`: the key's value in harness id's
// harness.json, a list one entry per line; --all prints the union of every installed directory's list, each
// entry a path inside its base (no absolute or climbing entry). Exit 2 on an unknown key or unreadable file.
func runHarnessFieldCmd(args []string, out io.Writer) int {
	if len(args) != 2 || !slices.Contains(manifestFieldNames(), args[1]) {
		fmt.Fprintln(os.Stderr, "usage: poseidon-init harness-field <id>|--all <key>; keys:", manifestFieldNames())
		return 2
	}
	var values []string
	if args[0] == "--all" {
		for _, m := range readHarnessManifests() {
			vs := manifestField(m, args[1])
			for _, v := range vs {
				climbs := slices.Contains(strings.Split(v, "/"), "..")
				if v != "" && !filepath.IsAbs(v) && !climbs && !strings.ContainsAny(v, "\n\r") {
					values = append(values, v)
				}
			}
		}
		slices.Sort(values)
		values = slices.Compact(values)
	} else {
		dir := findHarnessDir(args[0])
		if dir == "" {
			fmt.Fprintf(os.Stderr, "poseidon-init: harness %q has no directory\n", args[0])
			return 2
		}
		m, err := harness.ReadManifest(dir)
		if err != nil {
			fmt.Fprintln(os.Stderr, "poseidon-init: "+err.Error())
			return 2
		}
		values = manifestField(m, args[1])
	}
	for _, v := range values {
		fmt.Fprintln(out, v)
	}
	return 0
}

// manifestFieldNames are the harness.json keys harness-field takes.
func manifestFieldNames() []string {
	t := reflect.TypeFor[harness.Manifest]()
	out := make([]string, 0, t.NumField())
	for f := range t.Fields() {
		name, _, _ := strings.Cut(f.Tag.Get("json"), ",")
		out = append(out, name)
	}
	return out
}

// manifestField is m's value of key, a list one entry per element; nil for a key harness.json does not have.
func manifestField(m harness.Manifest, key string) []string {
	t, v := reflect.TypeFor[harness.Manifest](), reflect.ValueOf(m)
	for i := range t.NumField() {
		if name, _, _ := strings.Cut(t.Field(i).Tag.Get("json"), ","); name != key {
			continue
		}
		f := v.Field(i)
		if f.Kind() != reflect.Slice {
			return []string{fmt.Sprint(f.Interface())}
		}
		values := make([]string, f.Len())
		for j := range f.Len() {
			values[j] = f.Index(j).String()
		}
		return values
	}
	return nil
}

// renderHarnessMCP runs the harness directory's render-mcp with the servers as JSON on stdin.
func renderHarnessMCP(id string, servers []mcpspec.Server) error {
	in, err := json.Marshal(append([]mcpspec.Server{}, servers...))
	if err != nil {
		return err
	}
	return runHarnessScript(id, "render-mcp", in)
}

// errNoHarnessScript is a harness directory without the executable asked for: the harness skips that step.
var errNoHarnessScript = errors.New("the harness ships no such script")

// runHarnessScript runs the harness directory's executable name with in on stdin; a harness without
// one returns errNoHarnessScript, and a non-zero exit is an error.
func runHarnessScript(id, name string, in []byte, args ...string) error {
	dir := findHarnessDir(id)
	if dir == "" {
		return fmt.Errorf("%w: no directory for harness %q", errNoHarnessScript, id)
	}
	exe := filepath.Join(dir, name)
	if st, err := os.Stat(exe); err != nil || st.Mode()&0o111 == 0 {
		return fmt.Errorf("%w: %s", errNoHarnessScript, exe)
	}
	var stderr bytes.Buffer
	cmd := exec.Command(exe, args...)
	cmd.Stdin = bytes.NewReader(in)
	cmd.Stdout = os.Stderr
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("%s: %w: %s", exe, err, strings.TrimSpace(stderr.String()))
	}
	return nil
}

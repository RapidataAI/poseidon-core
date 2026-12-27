package main

import (
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/RapidataAI/poseidon-core/pkg/harness"
)

// Requirement is one item of the contract an org image must meet to run poseidon-platform.
type Requirement struct {
	Name string
	// Check is a /bin/sh command; empty means Name must resolve on PATH. With Min set, its
	// output must carry a version >= Min; without, it must exit 0.
	Check string
	Min   string
}

// Missing is a Requirement the image fails, with the reason the banner shows.
type Missing struct {
	Name, Reason string
}

func (m Missing) String() string { return m.Name + " (" + m.Reason + ")" }

// platformContract is what poseidon-os guarantees and the platform relies on.
var platformContract = []Requirement{
	{Name: "glibc", Check: "getconf GNU_LIBC_VERSION", Min: "2.36"},
	{Name: "bash"},
	{Name: "tmux"},
	{Name: "git"},
	{Name: "curl"},
	{Name: "jq"},
	{Name: "node", Check: "node --version", Min: "22"},
	{Name: "python3", Check: "python3 --version", Min: "3.12"},
	{Name: "agent user", Check: `test "$(id -u)" = 1000 && test -w "$HOME"`},
}

func doctor(reqs []Requirement) []Missing {
	var missing []Missing
	for _, r := range reqs {
		if reason := check(r); reason != "" {
			missing = append(missing, Missing{Name: r.Name, Reason: reason})
		}
	}
	return missing
}

func check(r Requirement) string {
	if r.Check == "" {
		if _, err := exec.LookPath(r.Name); err != nil {
			return "not on PATH"
		}
		return ""
	}
	out, err := exec.Command("/bin/sh", "-c", r.Check).CombinedOutput()
	if r.Min == "" {
		if err != nil {
			return "check failed: " + r.Check
		}
		return ""
	}
	if err != nil {
		return "not found"
	}
	got := versionRe.FindString(string(out))
	if got == "" {
		return "no version in " + strings.TrimSpace(string(out))
	}
	if compareVersions(got, r.Min) < 0 {
		return got + " < " + r.Min
	}
	return ""
}

var versionRe = regexp.MustCompile(`\d+(\.\d+)*`)

func compareVersions(a, b string) int {
	as, bs := strings.Split(a, "."), strings.Split(b, ".")
	for i := 0; i < len(as) || i < len(bs); i++ {
		var x, y int
		if i < len(as) {
			x, _ = strconv.Atoi(as[i])
		}
		if i < len(bs) {
			y, _ = strconv.Atoi(bs[i])
		}
		if x != y {
			if x < y {
				return -1
			}
			return 1
		}
	}
	return 0
}

// runDoctor prints what the image lacks and records it where the session header reads boot state. On a
// sound image it scans the mounted modules and writes modules.env, which the entrypoint sources next.
func runDoctor() int {
	missing := doctor(platformContract)
	if len(missing) == 0 {
		mods, err := loadModules()
		if err == nil {
			err = writeModulesEnv(modulesEnvFile(), mods)
		}
		if err != nil {
			fmt.Fprintln(os.Stderr, "doctor: "+err.Error())
			_ = writeStatus(assembleConfigFromEnv().dataDir, status{Waiting: err.Error()})
			return 1
		}
		fmt.Printf("doctor: image meets the poseidon-platform contract; %d module(s) mounted\n", len(mods))
		for _, f := range skippedModuleHooks(mods) {
			fmt.Fprintln(os.Stderr, "doctor: WARN: "+f)
		}
		for _, w := range unheardModuleHooks(mods, os.Getenv("POSEIDON_HARNESS")) {
			fmt.Println("doctor: " + w)
		}
		return 0
	}
	names := make([]string, len(missing))
	for i, m := range missing {
		names[i] = m.String()
	}
	msg := "missing: " + strings.Join(names, ", ")
	fmt.Fprintln(os.Stderr, "doctor: "+msg)
	_ = writeStatus(assembleConfigFromEnv().dataDir, status{Waiting: "image " + msg})
	return 1
}

// skippedModuleHooks names each mounted module whose hooks never run because its module.json is apiVersion 1.
func skippedModuleHooks(mods []ModuleDir) []string {
	var out []string
	for _, m := range mods {
		if m.HooksSkipped {
			out = append(out, fmt.Sprintf("module %s: hooks need module.json apiVersion %d; its hooks are skipped",
				m.Spec.ID, moduleHooksAPIVersion))
		}
	}
	return out
}

// unheardModuleHooks names each mounted module's hook event that harness id's shim never sends poseidon-event, and
// each hook key this platform does not know, so that hook never runs here.
func unheardModuleHooks(mods []ModuleDir, id string) []string {
	var out []string
	for _, mod := range mods {
		for _, key := range mod.UnknownHookEvents {
			out = append(out, fmt.Sprintf("module %s hooks %s, which this platform does not know; that hook never runs",
				mod.Spec.ID, key))
		}
	}
	dir := findHarnessDir(id)
	if dir == "" {
		return out
	}
	m, err := harness.ReadManifest(dir)
	if err != nil {
		return out
	}
	for _, mod := range mods {
		for _, event := range slices.Sorted(maps.Keys(mod.Hooks)) {
			if !slices.Contains(m.Events, event) {
				out = append(out, fmt.Sprintf("module %s hooks %s, which harness %s does not emit; that hook never runs here",
					mod.Spec.ID, event, id))
			}
		}
	}
	return out
}

func writeModulesEnv(path string, mods []ModuleDir) error {
	body := modulesEnv(mods, getenvDefault("POSEIDON_BIN", "/opt/poseidon/bin"), harnessesRoot(), os.Getenv("PATH"))
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	return os.WriteFile(path, []byte(body), 0o644)
}

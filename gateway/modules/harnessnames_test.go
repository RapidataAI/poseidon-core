package modules_test

import (
	"bufio"
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// harnessName matches a harness id or a model family a harness module owns.
var harnessName = regexp.MustCompile(`(?i)\b(claude|codex|opencode|kimi|muse|antigravity)\b|\b(gemini|gpt)-`)

// harnessModules are where core's harness modules live; everything there may name a harness.
var harnessModules = []string{"gateway/modules/claude/", "frontend/src/modules/claude/", "packs/modules/claude/",
	"gateway/modules/openrouter/", "frontend/src/modules/openrouter/"}

// harnessNameExempt are paths whose words are not core code: docs, tests and their fixtures,
// applied migrations, generated CRDs (checked at api/v1alpha1) and this repo's own agent tooling.
var harnessNameExempt = regexp.MustCompile(`\.md$|^docs/|^website/|_test\.go$|\.test\.tsx?$|\.stories\.tsx$|/testdata/|^frontend/mock/|` +
	`/migrations/|^config/crd/|^helm/poseidon/templates/crds/|^\.claude/|^\.github/CODEOWNERS$`)

// harnessNameAllowed are the few places outside the module that must name it. An empty match allows
// every line of the file.
var harnessNameAllowed = []struct{ path, match, why string }{
	{"api/v1alpha1/vessel_types.go", `kubebuilder:default="claude"`, "the native provider's stored value"},
	{"pkg/moduleapi/agents.go", `"claude"`, "the native provider's stored value"},
	{"gateway/internal/usercreds/usercreds.go", `"user-claude-"`, "the per-user Secret prefix, stored on vessels"},
	{"gateway/modules/memory/module.go", `claude`, "the memory module dreams on the claude module, which it Requires"},
	{"gateway/modules/all/core.go", "", "core's module list compiles the claude module in"},
	{"frontend/src/modules/core.ts", "", "core's module list compiles the claude module in"},
	{"frontend/vite.config.ts", "./src/modules/claude", "core's module list compiles the claude module in"},
	{"operator/all/all.go", "", "core's operator composition installs the claude and openrouter modules' harnesses"},
	{"hack/apidiff/packages.txt", "gateway/modules/claude", "the module API check covers the claude module's packages deployments import"},
	{"sqlc.yaml", "gateway/modules/claude/", "the claude module's sqlc package"},
	{"images/platform/Dockerfile", "", "the platform image keeps the old paths of the claude module's commands"},
	{".github/workflows/release.yml", "claude", "the claude module's image, and the old command paths the platform keeps"},
	{"images/composite.Dockerfile", "", "the composite mounts the claude module's image"},
	{"images/which.golden", "poseidon-", "the claude module's in-pod commands on PATH"},
	{"helm/poseidon/values.yaml", "", "the chart's modules.claude switch and default harness"},
	{"helm/poseidon/values.schema.json", `"claude": {`, "the closed schema names every core module, the claude module's switch included"},
	{"helm/poseidon/values-quickstart.yaml", "", "the quickstart values enable the claude module"},
	{"helm/poseidon/templates/NOTES.txt", "", "the chart's modules.claude switch and default harness"},
	{"helm/poseidon/templates/gateway/deployment.yaml", "", "the chart's modules.claude switch and default harness"},
	{".env.example", "", "the claude module's switch and default harness"},
	{"docker-compose.yml", "", "the local sandbox runs the example org image's harness"},
	{"vessel/.env.example", "", "the local sandbox runs the example org image's harness"},
	{"docker-bake.hcl", "", "the example org image ships Claude Code"},
	{"examples/org/image/", "", "the example org image ships Claude Code"},
	{"renovate.json", "", "the example org image's CLI pin"},
	{".github/workflows/ci.yml", "", "Claude Code's terms: no public image may carry it"},
	{"pkg/packs/", "CLAUDE.md", "packs refuse the legacy context file by name"},
	{"hack/check-docs-sync.sh", "CLAUDE.md", "this repo's own context file"},
	{"hack/check-context-budget.sh", "CLAUDE.md", "this repo's own context file"},
	{".gitignore", ".claude/", "this repo's own agent tooling"},
	{".dockerignore", ".claude/", "this repo's own agent tooling"},
}

// Core names no harness: a harness is a module, and core reaches it only through seams. A hit here
// belongs in the module, or behind a descriptor, adapter or harness directory.
func TestCoreNamesNoHarness(t *testing.T) {
	root := repoRoot(t)
	cmd := exec.Command("git", "ls-files", "-z", "--cached", "--others", "--exclude-standard")
	cmd.Dir = root
	out, err := cmd.Output()
	if err != nil {
		t.Skipf("git ls-files: %v", err)
	}
	used := make([]bool, len(harnessNameAllowed))
	for path := range strings.SplitSeq(strings.TrimRight(string(out), "\x00"), "\x00") {
		if path == "" || harnessNameExempt.MatchString(path) || hasAnyPrefix(path, harnessModules) {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(root, path))
		if err != nil || bytes.IndexByte(raw, 0) >= 0 {
			continue
		}
		sc := bufio.NewScanner(bytes.NewReader(raw))
		sc.Buffer(nil, 1<<22)
		for n := 1; sc.Scan(); n++ {
			line := sc.Text()
			if !harnessName.MatchString(line) {
				continue
			}
			if i := allowedHarnessName(path, line); i >= 0 {
				used[i] = true
				continue
			}
			t.Errorf("%s:%d names a harness: %s", path, n, strings.TrimSpace(line))
		}
	}
	for i, a := range harnessNameAllowed {
		if !used[i] {
			t.Errorf("allowed %s %q (%s) names no harness any more: drop it", a.path, a.match, a.why)
		}
	}
}

// allowedHarnessName is the index of the harnessNameAllowed entry admitting line of path, else -1.
func allowedHarnessName(path, line string) int {
	for i, a := range harnessNameAllowed {
		if (path == a.path || strings.HasSuffix(a.path, "/") && strings.HasPrefix(path, a.path)) &&
			strings.Contains(line, a.match) {
			return i
		}
	}
	return -1
}

func hasAnyPrefix(s string, prefixes []string) bool {
	for _, p := range prefixes {
		if strings.HasPrefix(s, p) {
			return true
		}
	}
	return false
}

package modules_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// nativeCompare matches a comparison against NativeProvider, which misses the "native" spelling.
var nativeCompare = regexp.MustCompile(`NativeProvider\)?\s*[!=]=|[!=]=\s*([\w.]+\()?(moduleapi\.)?NativeProvider\b`)

// Outside moduleapi and vesselspec, core asks moduleapi.IsNativeProvider whether a provider is the native one.
func TestNoRawNativeProviderComparison(t *testing.T) {
	root := repoRoot(t)
	cmd := exec.Command("git", "ls-files", "-z", "--cached", "--others", "--exclude-standard", "*.go")
	cmd.Dir = root
	out, err := cmd.Output()
	if err != nil {
		t.Skipf("git ls-files: %v", err)
	}
	for path := range strings.SplitSeq(strings.TrimRight(string(out), "\x00"), "\x00") {
		if path == "" || strings.HasSuffix(path, "_test.go") ||
			strings.HasPrefix(path, "pkg/moduleapi/") || strings.HasPrefix(path, "pkg/vesselspec/") {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(root, path))
		if err != nil {
			continue
		}
		for i, line := range strings.Split(string(raw), "\n") {
			if nativeCompare.MatchString(line) {
				t.Errorf("%s:%d compares to NativeProvider; use moduleapi.IsNativeProvider", path, i+1)
			}
		}
	}
}

package server

import (
	"bytes"
	"os/exec"
	"path/filepath"
	"regexp"
	"testing"

	"k8s.io/apimachinery/pkg/util/validation"
)

func TestTheChartLabelIsValidForEveryPublishedVersion(t *testing.T) {
	t.Parallel()
	helm, err := exec.LookPath("helm")
	if err != nil {
		t.Skip("helm is not on PATH")
	}
	label := regexp.MustCompile(`(?m)^\s*helm\.sh/chart: (.*)$`)
	for _, tc := range []struct{ name, version, want string }{
		{"release", "0.1.65", "poseidon-0.1.65"},
		{"per-release suffix", "0.3.0-v0-1-65", "poseidon-0.3.0"},
		// helm-controller appends the OCIRepository digest to the version of a chartRef release.
		{"flux OCIRepository", "0.1.65+e30b9a1f15ab", "poseidon-0.1.65"},
		{"flux OCIRepository with suffix", "0.3.0-v0-1-65+e30b9a1f15ab", "poseidon-0.3.0"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			pkg := exec.Command(helm, "package", chartWithoutDependencies(t), "--version", tc.version, "--destination", dir)
			if out, err := pkg.CombinedOutput(); err != nil {
				t.Fatalf("helm package: %v\n%s", err, out)
			}
			var stderr bytes.Buffer
			cmd := exec.Command(helm, append([]string{"template", "poseidon", filepath.Join(dir, "poseidon-"+tc.version+".tgz")}, requiredChartValues...)...)
			cmd.Stderr = &stderr
			out, err := cmd.Output()
			if err != nil {
				t.Fatalf("helm template: %v\n%s", err, stderr.String())
			}
			matches := label.FindAllSubmatch(out, -1)
			if len(matches) == 0 {
				t.Fatal("no helm.sh/chart label rendered")
			}
			for _, m := range matches {
				got := string(m[1])
				if got != tc.want {
					t.Fatalf("helm.sh/chart = %q, want %q", got, tc.want)
				}
				if errs := validation.IsValidLabelValue(got); len(errs) > 0 {
					t.Fatalf("helm.sh/chart %q: %v", got, errs)
				}
			}
		})
	}
}

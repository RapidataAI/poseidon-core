package authz

import (
	"flag"
	"os"
	"strings"
	"testing"
)

var update = flag.Bool("update", false, "rewrite testdata/lint.golden")

// One line per deny code, in the shape the deployment's CI shows.
func TestLintGolden(t *testing.T) {
	got, err := Lint(os.DirFS("testdata/lint"), testCatalog(t))
	if err != nil {
		t.Fatal(err)
	}
	out := strings.Join(got, "\n") + "\n"
	if *update {
		if err := os.WriteFile("testdata/lint.golden", []byte(out), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile("testdata/lint.golden")
	if err != nil {
		t.Fatal(err)
	}
	if out != string(want) {
		t.Errorf("lint output:\n%s\nwant:\n%s", out, want)
	}
}

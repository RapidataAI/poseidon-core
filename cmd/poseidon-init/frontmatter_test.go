package main

import (
	"bytes"
	"path/filepath"
	"testing"
)

// The shell scripts read a skill's frontmatter as the gateway does: quoted, commented and folded values included.
func TestRunFrontmatterCmd(t *testing.T) {
	dir := t.TempDir()
	a, b := filepath.Join(dir, "a.md"), filepath.Join(dir, "b.md")
	put(t, a, "---\ndescription: >\n  Short\n  answers.\noutput-style: \"brief\" # default\n---\nbody\n")
	put(t, b, "---\nname: b\n---\n")
	for _, tc := range []struct {
		args []string
		want string
		code int
	}{
		{[]string{"output-style", a, b}, a + "\tbrief\n", 0},
		{[]string{"description", a}, a + "\tShort answers.\n", 0},
		{[]string{"output-style", b, filepath.Join(dir, "gone.md")}, "", 1},
		{[]string{"paths", a}, "", 2},
	} {
		var out bytes.Buffer
		if code := runFrontmatterCmd(tc.args, &out); code != tc.code || out.String() != tc.want {
			t.Errorf("%v: %d %q, want %d %q", tc.args, code, out.String(), tc.code, tc.want)
		}
	}
}

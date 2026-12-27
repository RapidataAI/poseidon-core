package packs

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"os"
	"path/filepath"
	"testing"
)

func TestTreeRoundTrip(t *testing.T) {
	in := Tree{"skills/a/SKILL.md": []byte("a"), "rules/rules.md": []byte("r"), "pack.yaml": []byte("locked: []\n")}
	arc, err := in.Archive()
	if err != nil {
		t.Fatal(err)
	}
	again, _ := in.Archive()
	if !bytes.Equal(arc, again) {
		t.Error("Archive is not deterministic")
	}
	out, err := Unarchive(bytes.NewReader(arc), MaxPackBytes)
	if err != nil || out.Hash() != in.Hash() {
		t.Fatalf("round trip = %v, %v", out, err)
	}
	dir := filepath.Join(t.TempDir(), "p")
	t.Cleanup(func() { _ = RemoveTree(dir) })
	if err := WriteTree(dir, out); err != nil {
		t.Fatal(err)
	}
	back, err := ReadTree(dir, MaxPackBytes)
	if err != nil || back.Hash() != in.Hash() {
		t.Fatalf("disk round trip = %v, %v", back, err)
	}
	if (Tree{"a": []byte("1")}).Hash() == (Tree{"a": []byte("2")}).Hash() {
		t.Error("Hash ignores content")
	}
}

func TestUnarchiveRefusesEscapes(t *testing.T) {
	for _, name := range []string{"../evil", "/abs", "a/../../b", "a/./b", ".."} {
		var buf bytes.Buffer
		gz := gzip.NewWriter(&buf)
		tw := tar.NewWriter(gz)
		_ = tw.WriteHeader(&tar.Header{Name: name, Mode: 0o644, Size: 1, Typeflag: tar.TypeReg})
		_, _ = tw.Write([]byte("x"))
		_ = tw.Close()
		_ = gz.Close()
		if _, err := Unarchive(&buf, MaxPackBytes); err == nil {
			t.Errorf("accepted %q", name)
		}
	}
	for _, ok := range []string{"skills/a/SKILL.md", "rules/rules.md", "settings.json", "skills/a/scripts/.gitignore"} {
		if !ValidPath(ok) {
			t.Errorf("rejected %q", ok)
		}
	}
}

func TestWriteTreeKeepsScriptsExecutable(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "p")
	t.Cleanup(func() { _ = RemoveTree(dir) })
	if err := WriteTree(dir, Tree{"scripts/setup.sh": []byte("#!/usr/bin/env bash\necho hi\n"), "SKILL.md": []byte("x")}); err != nil {
		t.Fatal(err)
	}
	for p, want := range map[string]os.FileMode{"scripts/setup.sh": 0o555, "SKILL.md": 0o444} {
		st, err := os.Stat(filepath.Join(dir, p))
		if err != nil || st.Mode().Perm() != want {
			t.Errorf("%s mode = %v, want %v", p, st.Mode().Perm(), want)
		}
	}
}

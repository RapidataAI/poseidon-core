package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestCopyPlatformTree(t *testing.T) {
	src := t.TempDir()
	dst := filepath.Join(src, "platform")

	for _, skip := range []string{"proc", "sys", "dev", "etc", "var", "run", "tmp"} {
		if err := os.MkdirAll(filepath.Join(src, skip), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(src, skip, "ignored"), []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(src, ".dockerenv"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(src, "bin"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, "bin", "entrypoint.sh"), []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("../share/tool", filepath.Join(src, "bin", "tool")); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(src, "share", "LICENSES"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, "share", "LICENSES", "ttyd.LICENSE"), []byte("MIT"), 0o644); err != nil {
		t.Fatal(err)
	}

	if err := copyPlatformTree(src, dst); err != nil {
		t.Fatalf("copyPlatformTree: %v", err)
	}

	for _, absent := range []string{"proc", "etc", "tmp", ".dockerenv", "platform"} {
		if _, err := os.Lstat(filepath.Join(dst, absent)); !os.IsNotExist(err) {
			t.Errorf("%s should not be copied into dst", absent)
		}
	}
	epInfo, err := os.Lstat(filepath.Join(dst, "bin", "entrypoint.sh"))
	if err != nil {
		t.Fatalf("entrypoint.sh missing: %v", err)
	}
	if epInfo.Mode().Perm() != 0o755 {
		t.Errorf("entrypoint.sh mode = %o, want 0755", epInfo.Mode().Perm())
	}
	linkTarget, err := os.Readlink(filepath.Join(dst, "bin", "tool"))
	if err != nil || linkTarget != "../share/tool" {
		t.Errorf("symlink = (%q, %v), want ../share/tool", linkTarget, err)
	}
	got, err := os.ReadFile(filepath.Join(dst, "share", "LICENSES", "ttyd.LICENSE"))
	if err != nil || string(got) != "MIT" {
		t.Errorf("license = (%q, %v), want MIT", got, err)
	}

	// Retry over an existing read-only file must succeed.
	if err := os.Chmod(filepath.Join(dst, "share", "LICENSES", "ttyd.LICENSE"), 0o444); err != nil {
		t.Fatal(err)
	}
	if err := copyPlatformTree(src, dst); err != nil {
		t.Fatalf("second copyPlatformTree over 0444 file failed: %v", err)
	}
}

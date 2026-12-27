package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestScrubStaleCredentials(t *testing.T) {
	tmp := t.TempDir()
	dataDir := filepath.Join(tmp, "data")
	homeDir := filepath.Join(tmp, "home")
	t.Setenv("HOME", homeDir)

	write := func(p, body string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	exists := func(p string) bool {
		_, err := os.Stat(p)
		return err == nil
	}

	ac := assembleConfig{dataDir: dataDir}

	// 0. Pre-existing PVC without owner marker: scrubs every installed harness's auth files and writes marker.
	stubRoot := filepath.Join(tmp, "harnesses")
	write(filepath.Join(stubRoot, "one", "harness.json"), `{"authFiles": [".one/auth.json"]}`)
	write(filepath.Join(stubRoot, "two", "harness.json"), `{"authFiles": [".two/config/token"]}`)
	t.Setenv("POSEIDON_HARNESSES_DIR", stubRoot)
	t.Setenv("POSEIDON_HARNESS_ROOTS", "")
	t.Setenv("POSEIDON_MODULES_ENV", filepath.Join(tmp, "none.env"))
	oneAuth := filepath.Join(dataDir, ".one", "auth.json")
	twoTok := filepath.Join(dataDir, ".two", "config", "token")
	write(oneAuth, `{"token":"prior-one"}`)
	write(twoTok, `{"token":"prior-two"}`)
	t.Setenv("POSEIDON_OWNER_ID", "u-alice")
	scrubStaleCredentials(ac)
	for _, p := range []string{oneAuth, twoTok} {
		if exists(p) {
			t.Fatalf("missing owner marker should scrub pre-existing %s", p)
		}
	}

	// 1. Same owner: harness auth files stay intact, including a harness first installed on this boot.
	write(filepath.Join(stubRoot, "three", "harness.json"), `{"authFiles": [".three/login"]}`)
	threeLogin := filepath.Join(dataDir, ".three", "login")
	write(oneAuth, `{"token":"alice-one"}`)
	write(twoTok, `{"token":"alice-two"}`)
	write(threeLogin, "alice-three")
	t.Setenv("POSEIDON_OWNER_ID", "u-alice")
	scrubStaleCredentials(ac)
	for _, p := range []string{oneAuth, twoTok, threeLogin} {
		if !exists(p) {
			t.Fatalf("same owner removed %s", p)
		}
	}

	// 2. Reassigned to Bob after harnesses two and three left with their module: the PVC remembers their auth
	// files, so all of the previous owner's harness auth files are scrubbed.
	for _, h := range []string{"two", "three"} {
		if err := os.RemoveAll(filepath.Join(stubRoot, h)); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("POSEIDON_OWNER_ID", "u-bob")
	scrubStaleCredentials(ac)
	for _, p := range []string{oneAuth, twoTok, threeLogin} {
		if exists(p) {
			t.Fatalf("reassigned vessel kept previous owner's credential file %s", p)
		}
	}

	// 3. Reassigned to Carol: authFiles globs expand within their base, never through a symlink out of it.
	write(filepath.Join(stubRoot, "stub", "harness.json"), `{"authFiles": [".stub/*.json", "~/.stub/*.json", "out/*.json"]}`)
	globbed, homeGlobbed := filepath.Join(dataDir, ".stub", "a.json"), filepath.Join(homeDir, ".stub", "b.json")
	unmatched, outside := filepath.Join(dataDir, ".stub", "keep.txt"), filepath.Join(tmp, "outside", "c.json")
	for _, p := range []string{globbed, homeGlobbed, unmatched, outside} {
		write(p, "{}")
	}
	if err := os.Symlink(filepath.Dir(outside), filepath.Join(dataDir, "out")); err != nil {
		t.Fatal(err)
	}
	t.Setenv("POSEIDON_OWNER_ID", "u-carol")
	scrubStaleCredentials(ac)
	if exists(globbed) || exists(homeGlobbed) || !exists(unmatched) || !exists(outside) {
		t.Fatalf("glob scrub: a=%v b=%v keep=%v outside=%v; want false false true true",
			exists(globbed), exists(homeGlobbed), exists(unmatched), exists(outside))
	}
}

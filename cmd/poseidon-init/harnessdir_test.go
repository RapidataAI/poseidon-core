package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// Core reaches a harness only through vessel/poseidon-harness.sh: a step's env lands in the caller (or
// nothing does when it fails), an unsupported stage (64) is skipped, a missing directory or executable is told
// apart, and fields read through poseidon-init harness-field, list fields unioned.
func TestHarnessDirDispatch(t *testing.T) {
	root := t.TempDir()
	write := func(p, body string, mode os.FileMode) {
		t.Helper()
		p = filepath.Join(root, p)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), mode); err != nil {
			t.Fatal(err)
		}
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	write("bin/poseidon-init", "#!/bin/sh\nexec "+exe+" \"$@\"\n", 0o755)
	write("stub/harness.json", `{"processName": "stubby", "transcriptStores": [".stub/sessions", "/etc", "../up"], "noticeFiles": [".stub/n"], "later": 1}`, 0o644)
	write("stub/boot", "#!/usr/bin/env bash\n"+
		`[ "$1" != gone ] || exit 64`+"\n"+
		`[ "$1" = pre ] || exit 3`+"\n"+
		`printf 'WRAPPER=%q\nunset LEAK\n' "/w/a b" >>"$POSEIDON_HARNESS_ENV"`+"\n", 0o755)
	write("other/harness.json", `{"transcriptStores": [".other/*.db", ".stub/sessions"]}`, 0o644)
	write("nojson/boot", "#!/bin/sh\n", 0o755)
	write("mods/modh/harness.json", `{"transcriptStores": [".modh/s"]}`, 0o644)
	const roots = `export POSEIDON_HARNESS_ROOTS="$POSEIDON_HARNESSES_DIR:$POSEIDON_HARNESSES_DIR/mods"; `
	write("modules.env", "export PATH='/x'\nexport POSEIDON_HARNESS_ROOTS='"+root+":"+root+"/mods'\n", 0o644)

	for _, tc := range []struct{ name, script, want string }{
		{"pre exports and unsets", `d=$(poseidon_harness_dir stub); poseidon_harness_step "$d" boot pre; ` +
			`echo "rc=$? W=${WRAPPER-} L=${LEAK-} E=${POSEIDON_HARNESS_ENV-}"`, "rc=0 W=/w/a b L= E="},
		{"a failing step exports nothing", `d=$(poseidon_harness_dir stub); poseidon_harness_step "$d" boot post; ` +
			`echo "rc=$? W=${WRAPPER-} L=${LEAK-}"`, "rc=3 W= L=keep"},
		{"an unsupported stage is skipped", `d=$(poseidon_harness_dir stub); poseidon_harness_step "$d" boot gone 2>/dev/null; ` +
			`echo "rc=$? L=${LEAK-}"`, "rc=0 L=keep"},
		{"a field of one harness", `poseidon_harness_field stub processName; poseidon_harness_field stub nope 2>/dev/null || echo "rc=$?"`,
			"stubby\nrc=2"},
		{"no such executable is a no-op", `d=$(poseidon_harness_dir other); poseidon_harness_step "$d" boot pre; echo "rc=$?"`, "rc=0"},
		{"no harness.json, no directory", `poseidon_harness_dir nojson || echo none; poseidon_harness_dir ../stub || echo bad`, "none\nbad"},
		{"lists union, dropping escapes", `poseidon_harness_paths transcriptStores`, ".other/*.db\n.stub/sessions"},
		{"a module's harness after core's", roots + `d=$(poseidon_harness_dir modh); echo "${d#"$POSEIDON_HARNESSES_DIR"/}"; ` +
			`d=$(poseidon_harness_dir stub); echo "${d#"$POSEIDON_HARNESSES_DIR"/}"`, "mods/modh\nstub"},
		{"lists union across roots", roots + `poseidon_harness_paths transcriptStores`, ".modh/s\n.other/*.db\n.stub/sessions"},
		{"a pod exec reads the roots doctor wrote", `POSEIDON_MODULES_ENV="$POSEIDON_HARNESSES_DIR/modules.env" ` +
			`poseidon_harness_dir modh >/dev/null && echo found`, "found"},
	} {
		cmd := exec.Command("bash", "-c", "set -uo pipefail; . ../../vessel/poseidon-harness.sh; "+tc.script)
		cmd.Env = append(os.Environ(), "POSEIDON_HARNESSES_DIR="+root, "POSEIDON_HARNESS_ROOTS=",
			"POSEIDON_BIN="+filepath.Join(root, "bin"), "POSEIDON_INIT_TEST_MAIN=1",
			"POSEIDON_MODULES_ENV="+filepath.Join(root, "none.env"), "LEAK=keep", "WRAPPER=")
		out, err := cmd.CombinedOutput()
		if got := strings.TrimSpace(string(out)); err != nil || got != tc.want {
			t.Errorf("%s: %q, %v; want %q", tc.name, got, err, tc.want)
		}
	}
}

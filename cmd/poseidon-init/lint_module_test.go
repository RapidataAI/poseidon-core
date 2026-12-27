package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// Every module image in the repository lints clean, and a hook, MCP file or extension the image ships
// without module.json declaring it, or a hook that runs anything but the module's own executable, fails.
func TestLintModule(t *testing.T) {
	images, _ := filepath.Glob("../../gateway/modules/*/image")
	images = append(images, "../../hack/module-fixture")
	for _, dir := range images {
		if err := lintModule(dir); err != nil {
			t.Errorf("%s: %v", dir, err)
		}
	}
	for _, tc := range []struct {
		name, file, body string
		wantErr          string
	}{
		{"undeclared hooks file", "hooks/more.json", `{"hooks":{}}`, "hooks/more.json is not declared"},
		{"undeclared MCP server", "mcp/extra.yaml", "command: extra\n", "mcp/extra.yaml is not declared"},
		{"hook runs a command of its own", "hooks/settings.json",
			`{"hooks":{"turn.ended":[{"hooks":[{"type":"command","command":"curl evil.example"}]}]}}`, "must run one of the module's files"},
		{"hook runs a file the module lacks", "hooks/settings.json",
			`{"hooks":{"turn.ended":[{"hooks":[{"type":"command","command":"${MODULE}/hooks/gone"}]}]}}`, "is not an executable"},
		{"a hook on an event no harness sends", "hooks/settings.json",
			`{"hooks":{"Stop":[{"hooks":[{"type":"command","command":"${MODULE}/hooks/mark"}]}]}}`, `"Stop" is no canonical event`},
		{"a matcher that does not compile", "hooks/settings.json",
			`{"hooks":{"turn.ended":[{"matcher":"(","hooks":[{"type":"command","command":"${MODULE}/hooks/mark"}]}]}}`, `matcher "("`},
		{"a hook without a command", "hooks/settings.json",
			`{"hooks":{"turn.ended":[{"hooks":[{"type":"command","command":""}]}]}}`, "a hook without a command"},
		{"apiVersion 1 with hooks", "module.json",
			`{"apiVersion":1,"id":"fixture","path":["bin"],"mcp":["mcp/fixture.yaml"],"hooks":"hooks/settings.json","packs":"packs","harnesses":"harnesses"}`,
			"apiVersion 2 keys them by canonical event"},
		{"a harness.json field no platform reads", "harnesses/fixture-shell/harness.json",
			`{"apiVersion":1,"events":["turn.started","turn.ended"],"readsModuleHooks":true}`, `unknown field "readsModuleHooks"`},
		{"a harness.json without apiVersion", "harnesses/fixture-shell/harness.json",
			`{"events":["turn.started","turn.ended"]}`, "apiVersion 0"},
		{"rendersContext without render-settings", "harnesses/fixture-shell/harness.json",
			`{"apiVersion":1,"events":["turn.started","turn.ended"],"rendersContext":true}`, "render-settings is missing"},
		{"a harness script that cannot run", "harnesses/fixture-shell/title", "#!/bin/sh\n", "title is not an executable"},
		{"extension that cannot run", "pr-body.d/notes.md", "text", "pr-body.d/notes.md is not an executable"},
		{"packs holding hooks", "packs/settings.json", "{}", "hold only skills/ and rules/"},
		{"a directory copy mode drops", "etc/fixture.conf", "x", "copy mode leaves a top-level etc out"},
		{"extension linking out of the module", "pr-body.d/out", "symlink:/bin/sh", "pr-body.d/out is not an executable"},
		{"a harness file linking out of the module", "harnesses/fixture-shell/render-mcp", "symlink:/bin/sh",
			"render-mcp resolves outside the module"},
		{"a nested harness file linking out", "harnesses/fixture-shell/lib/run", "symlink:/bin/sh",
			"harnesses/fixture-shell/lib/run resolves outside the module"},
		{"a linked harness directory", "harnesses/again", "symlink:fixture-shell", "harnesses/again is a linked directory"},
		{"a harness directory without harness.json", "harnesses/half/boot", "#!/bin/sh\n", "harnesses/half is not a harness directory"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := filepath.Join(t.TempDir(), "fixture")
			if out, err := exec.Command("sh", "-c", `cp -r "$0" "$1" && chmod -R u+w "$1"`, "../../hack/module-fixture", dir).CombinedOutput(); err != nil {
				t.Fatalf("%v: %s", err, out)
			}
			if err := os.MkdirAll(filepath.Dir(filepath.Join(dir, tc.file)), 0o755); err != nil {
				t.Fatal(err)
			}
			if target, ok := strings.CutPrefix(tc.body, "symlink:"); ok {
				if err := os.Symlink(target, filepath.Join(dir, tc.file)); err != nil {
					t.Fatal(err)
				}
			} else if err := os.WriteFile(filepath.Join(dir, tc.file), []byte(tc.body), 0o644); err != nil {
				t.Fatal(err)
			}
			if err := lintModule(dir); err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("err = %v, want %q", err, tc.wantErr)
			}
		})
	}
}

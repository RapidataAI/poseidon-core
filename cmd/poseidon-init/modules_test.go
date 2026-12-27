package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The mounted modules' module.json: PATH, env, MCP servers and hooks merge in id order, and an unknown
// apiVersion, a field this platform does not read, an escaping path or a bin, variable or MCP id two claim fails.
func TestScanModules(t *testing.T) {
	const alpha = `{"apiVersion":2,"id":"alpha","path":["bin"],"env":{"A_HOME":"${MODULE}/share"},` +
		`"mcp":["mcp/alpha.yaml"],"hooks":"hooks/settings.json","packs":"packs","harnesses":"harnesses"}`
	base := map[string]string{
		"alpha/module.json":               alpha,
		"alpha/bin/alpha-tool":            "",
		"alpha/mcp/alpha.yaml":            "command: alpha-tool\nargs: [--root, \"${MODULE}\"]\nenv: {LD_LIBRARY_PATH: \"${MODULE}/lib\"}\n",
		"alpha/hooks/settings.json":       `{"hooks":{"tool.finished":[{"matcher":"mcp/alpha/.*","hooks":[{"type":"command","command":"alpha-mark"}]}]}}`,
		"alpha/harnesses/al/harness.json": `{}`,
		"beta/module.json":                `{"apiVersion":1,"id":"beta","path":["bin"]}`,
		"beta/bin/beta-tool":              "",
	}
	for _, tc := range []struct {
		name    string
		change  map[string]string
		ids     []string
		want    string // modules.env, the servers' ids and args, the hook commands
		wantErr string
	}{
		{name: "merges in id order", want: "export PATH='/p/bin:R/alpha/bin:R/beta/bin:/usr/bin'\n" +
			"export POSEIDON_HARNESS_ROOTS='/p/harnesses:R/alpha/harnesses'\n" +
			"export A_HOME='R/alpha/share'\n|alpha --root R/alpha R/alpha/lib|alpha-mark"},
		{name: "an apiVersion 1 module's hooks are skipped", change: map[string]string{
			"alpha/module.json": strings.Replace(alpha, `"apiVersion":2`, `"apiVersion":1`, 1)},
			want: "export PATH='/p/bin:R/alpha/bin:R/beta/bin:/usr/bin'\n" +
				"export POSEIDON_HARNESS_ROOTS='/p/harnesses:R/alpha/harnesses'\n" +
				"export A_HOME='R/alpha/share'\n|alpha --root R/alpha R/alpha/lib|"},
		{name: "only the mounted ids", ids: []string{"beta"},
			want: "export PATH='/p/bin:R/beta/bin:/usr/bin'\nexport POSEIDON_HARNESS_ROOTS='/p/harnesses'\n||"},
		{name: "a harness core ships", change: map[string]string{"beta/module.json": `{"apiVersion":1,"id":"beta","harnesses":"h"}`,
			"beta/h/claude/harness.json": `{}`}, wantErr: `harness "claude" is also the platform's`},
		{name: "two modules ship one harness", change: map[string]string{"beta/module.json": `{"apiVersion":1,"id":"beta","harnesses":"h"}`,
			"beta/h/al/harness.json": `{}`}, wantErr: `harness "al" is also alpha's`},
		{name: "a harness directory without harness.json", change: map[string]string{"beta/module.json": `{"apiVersion":1,"id":"beta","harnesses":"h"}`,
			"beta/h/x/boot": ""}, wantErr: "h/x is not a harness directory"},
		{name: "unknown apiVersion", change: map[string]string{"beta/module.json": `{"apiVersion":3,"id":"beta"}`},
			wantErr: "apiVersion 3"},
		{name: "unread field", change: map[string]string{"beta/module.json": `{"apiVersion":1,"id":"beta","bins":["bin"]}`},
			wantErr: `unknown field "bins"`},
		{name: "id is not its directory", change: map[string]string{"beta/module.json": `{"apiVersion":1,"id":"gamma"}`},
			wantErr: `names id "gamma"`},
		{name: "path leaves the module", change: map[string]string{"beta/module.json": `{"apiVersion":1,"id":"beta","path":["../alpha/bin"]}`},
			wantErr: "not a path inside the module"},
		{name: "a hook that is not a command", change: map[string]string{"alpha/hooks/settings.json": `{"hooks":{"turn.ended":[{"hooks":[{"type":"http","command":"x"}]}]}}`},
			wantErr: `hooks run commands only, not "http"`},
		{name: "a harness linked in from outside the module", change: map[string]string{
			"beta/module.json": `{"apiVersion":1,"id":"beta","harnesses":"h"}`, "beta/h/al": "symlink:../../alpha/harnesses/al"},
			wantErr: "al resolves outside the module"},
		{name: "a path that splits PATH", change: map[string]string{"beta/module.json": `{"apiVersion":1,"id":"beta","path":["b:/tmp"]}`},
			wantErr: "not a path inside the module"},
		{name: "reserved variable", change: map[string]string{"beta/module.json": `{"apiVersion":1,"id":"beta","env":{"LD_LIBRARY_PATH":"x"}}`},
			wantErr: `may not set "LD_LIBRARY_PATH"`},
		{name: "two modules ship one bin", change: map[string]string{"beta/bin/alpha-tool": ""}, wantErr: `bin "alpha-tool" is also alpha's`},
		{name: "a module shadows the platform", change: map[string]string{"beta/bin/poseidon-api": ""},
			wantErr: `bin "poseidon-api" is also the platform's`},
		{name: "two modules set one variable", change: map[string]string{
			"beta/module.json": `{"apiVersion":1,"id":"beta","env":{"A_HOME":"x"}}`}, wantErr: `variable "A_HOME" is also alpha's`},
		{name: "two modules serve one MCP id", change: map[string]string{
			"beta/module.json": `{"apiVersion":1,"id":"beta","mcp":["mcp/alpha.yaml"]}`, "beta/mcp/alpha.yaml": "command: beta-tool\n"},
			wantErr: `MCP server "alpha" is also alpha's`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root, platformBin, coreHarnesses := t.TempDir(), t.TempDir(), t.TempDir()
			put(t, filepath.Join(platformBin, "poseidon-api"), "")
			put(t, filepath.Join(coreHarnesses, "claude", "harness.json"), "{}")
			for p, body := range base {
				put(t, filepath.Join(root, p), body)
			}
			for p, body := range tc.change {
				if target, ok := strings.CutPrefix(body, "symlink:"); ok {
					if err := os.MkdirAll(filepath.Dir(filepath.Join(root, p)), 0o755); err != nil {
						t.Fatal(err)
					}
					if err := os.Symlink(target, filepath.Join(root, p)); err != nil {
						t.Fatal(err)
					}
					continue
				}
				put(t, filepath.Join(root, p), body)
			}
			mods, err := scanModules(root, tc.ids, platformBin, coreHarnesses)
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("err = %v, want %q", err, tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			var servers, hooks []string
			for _, m := range mods {
				for _, s := range m.Servers {
					servers = append(servers, s.ID+" "+strings.Join(s.Args, " ")+" "+s.Env["LD_LIBRARY_PATH"])
				}
				hooks = append(hooks, hookCommands(m.Hooks)...)
			}
			got := strings.Join([]string{modulesEnv(mods, "/p/bin", "/p/harnesses", "/p/bin:/usr/bin"), strings.Join(servers, ","), strings.Join(hooks, ",")}, "|")
			if got = strings.ReplaceAll(got, root, "R"); got != tc.want {
				t.Errorf("got  %q\nwant %q", got, tc.want)
			}
		})
	}
}

func put(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
}

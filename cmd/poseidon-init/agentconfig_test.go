package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/RapidataAI/poseidon-core/pkg/agentconfig"
	"github.com/RapidataAI/poseidon-core/pkg/packs"
)

// The agent config reaches the file and the harness's render-settings alike; a failing render fails the boot.
func TestRenderAgentConfig(t *testing.T) {
	profiled := &packs.Snapshot{Settings: &packs.Settings{OutputStyle: "concise"},
		Profile: &packs.Profile{Name: "triage", Deny: []string{"Bash"}, Web: true}}
	for _, tc := range []struct {
		name    string
		script  string // "" ships no render-settings
		snap    *packs.Snapshot
		otlp    string
		wantErr bool
	}{
		{name: "render-settings gets the config and the stage", snap: profiled, otlp: "http://collector:4317",
			script: "#!/bin/sh\ncat >\"$DATA_DIR/stdin.json\"\necho \"$1\" >\"$DATA_DIR/stage\"\n"},
		{name: "no render-settings still writes the config"},
		{name: "a failing render-settings fails the boot", script: "#!/bin/sh\nexit 3\n", wantErr: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dataDir, harnesses := t.TempDir(), t.TempDir()
			writeFile(t, filepath.Join(harnesses, "stub", "harness.json"), `{"rendersContext": true}`)
			if tc.script != "" {
				exe := filepath.Join(harnesses, "stub", "render-settings")
				writeFile(t, exe, tc.script)
				if err := os.Chmod(exe, 0o755); err != nil {
					t.Fatal(err)
				}
			}
			withEnv(t, map[string]string{"DATA_DIR": dataDir, "POSEIDON_HARNESSES_DIR": harnesses, "POSEIDON_HARNESS": "stub",
				"POSEIDON_AGENT_OTLP_ENDPOINT": tc.otlp, "POSEIDON_AGENT_MODE": "", "POSEIDON_DISABLE_USER_MEMORY": "1"})
			if !assembleConfigFromEnv().rendersContext {
				t.Error("harness.json rendersContext not read")
			}
			lay := layout{skills: []agentconfig.Skill{{Name: "s", Dir: "/packs/s", Listed: true}}}
			err := renderAgentConfig(dataDir, agentConfigFor(dataDir, tc.snap, lay), "boot")
			if (err != nil) != tc.wantErr {
				t.Fatalf("err = %v, want error %v", err, tc.wantErr)
			}
			var cfg agentconfig.Config
			b, err := os.ReadFile(agentconfig.Path(dataDir))
			if err == nil {
				err = json.Unmarshal(b, &cfg)
			}
			if err != nil || cfg.Harness != "stub" || cfg.AgentMode != "build" || cfg.MemoryDir != "" ||
				cfg.Workspace != filepath.Join(dataDir, "workspace") || len(cfg.Skills) != 1 || cfg.Rules == nil {
				t.Fatalf("agent config = %s (%v)", b, err)
			}
			if (cfg.OTel != nil) != (tc.otlp != "") || (cfg.Profile != nil) != (tc.snap != nil) || cfg.User.NotifyTerminal != (tc.snap == nil) {
				t.Errorf("agent config otel=%+v profile=%+v user=%+v", cfg.OTel, cfg.Profile, cfg.User)
			}
			if cfg.Profile != nil && (!slices.Equal(cfg.Profile.DenyTools, []string{"Bash"}) || !cfg.Profile.Web) {
				t.Errorf("profile = %+v, want the pack's deny list as is", cfg.Profile)
			}
			if tc.snap == nil {
				return
			}
			stdin, _ := os.ReadFile(filepath.Join(dataDir, "stdin.json"))
			stage, _ := os.ReadFile(filepath.Join(dataDir, "stage"))
			if string(stdin)+"\n" != string(b) || string(stage) != "boot\n" {
				t.Errorf("render-settings got %q with stage %q; want the config file's JSON and boot", stdin, stage)
			}
		})
	}
}

func TestWriteUserSettingsFile(t *testing.T) {
	dir := t.TempDir()
	if err := writeUserSettingsFile(dir, userSettingsFor(&packs.Snapshot{Settings: &packs.Settings{}})); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(filepath.Join(dir, ".poseidon", "user-settings"))
	if err != nil {
		t.Fatal(err)
	}
	if got := string(b); got != "outputStyle=\nnotifyTerminal=false\n" {
		t.Errorf("user-settings = %q; the hooks grep for exact lines", got)
	}
}

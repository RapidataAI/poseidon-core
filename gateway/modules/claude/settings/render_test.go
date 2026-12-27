package settings

import (
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/RapidataAI/poseidon-core/pkg/agentconfig"
	"github.com/RapidataAI/poseidon-core/pkg/packs"
)

var fixturePacks = map[string]string{
	"platform/rules/rules.md":          "# Platform\n",
	"platform/skills/shown/SKILL.md":   "---\nname: shown\ndescription: Do shown.\n---\n",
	"platform/skills/hidden/SKILL.md":  "---\nname: hidden\ndescription: Do hidden.\nlisted: false\n---\n",
	"orgs/acme/rules/rules.md":         "# Acme\n",
	"orgs/acme/rules/backend.md":       "---\npaths:\n  - \"backend/**\"\n---\n\n# Backend\n",
	"orgs/acme/skills/deploy/SKILL.md": "---\nname: deploy\ndescription: Do deploy.\n---\n",
	"users/ada/rules/rules.md":         "mine\n",
	"users/ada/skills/notes/SKILL.md":  "---\nname: notes\ndescription: Do notes.\n---\n",
}

func put(t *testing.T, p, body string, mode os.FileMode) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(body), mode); err != nil {
		t.Fatal(err)
	}
}

// dumpTree lists every file and symlink under root but the packs and the core-owned skills/ farm.
// The farm's signature hashes absolute paths, so it is left out.
func dumpTree(t *testing.T, root string) string {
	t.Helper()
	var b strings.Builder
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(root, p)
		if rel == "packs" || rel == filepath.Join("data", "workspace", "skills") {
			return filepath.SkipDir
		}
		if d.IsDir() || d.Name() == ".poseidon-skills-sig" {
			return nil
		}
		if d.Type()&fs.ModeSymlink != 0 {
			tgt, _ := os.Readlink(p)
			fmt.Fprintf(&b, "-- %s -> %s --\n", rel, strings.ReplaceAll(tgt, root, "$ROOT"))
			return nil
		}
		st, _ := os.Stat(p)
		body, _ := os.ReadFile(p)
		text := strings.ReplaceAll(string(body), root, "$ROOT")
		fmt.Fprintf(&b, "-- %s (%04o, %d bytes) --\n%s\n", rel, st.Mode().Perm(), len(text), text)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return b.String()
}

// layoutOf mirrors what poseidon-init puts in the agent config for these packs.
func layoutOf(t *testing.T, root string) ([]agentconfig.Skill, []agentconfig.Rule) {
	t.Helper()
	ps, err := packs.LoadAll(root)
	if err != nil {
		t.Fatal(err)
	}
	var skills []agentconfig.Skill
	for _, s := range packs.PlanSkills(ps).Skills {
		skills = append(skills, agentconfig.Skill{Name: s.Name, Dir: s.Dir, Listed: packs.Listed(s.Frontmatter)})
	}
	var rules []agentconfig.Rule
	for _, p := range ps {
		for _, r := range p.Rules {
			rules = append(rules, agentconfig.Rule{File: packs.RuleFile(p, r), Body: r.Body, User: p.Scope == packs.ScopeUser})
		}
	}
	return skills, rules
}

// The testdata goldens are what poseidon-init wrote for a claude vessel before rendering moved here.
func TestRender_MatchesGolden(t *testing.T) {
	for _, tc := range []struct {
		name    string
		cfg     agentconfig.Config
		token   string
		memory  bool
		prepare func(t *testing.T, root string)
	}{
		{name: "build-dashq-otel", token: "oat",
			cfg: agentconfig.Config{AgentMode: "build", DashboardQuestions: true, AutoApproveMCP: true,
				User: agentconfig.User{NotifyTerminal: true},
				OTel: &agentconfig.OTel{Endpoint: "http://collector:4317",
					ResourceAttributes: "poseidon.harness=claude,poseidon.vessel=ves-a", CaptureContent: true}}},
		{name: "plan-profile",
			cfg: agentconfig.Config{AgentMode: "plan", Profile: &agentconfig.Profile{DenyTools: []string{"Edit", "Bash"}}},
			prepare: func(t *testing.T, root string) {
				put(t, filepath.Join(root, "data", "agent", ".claude.json"),
					`{"fableOverageConsentV2":{"o1":true},"numStartups":0}`, 0o644)
			}},
		{name: "user-settings-memory", token: "oat", memory: true,
			cfg: agentconfig.Config{AgentMode: "build", DashboardQuestions: true, AutoApproveMCP: true,
				User: agentconfig.User{OutputStyle: "Explanatory", DisableAutoCompact: true, AutoCompactWindow: 400_000,
					ProgressUpdates: true}},
			prepare: func(t *testing.T, root string) {
				put(t, filepath.Join(root, "data", ".claude", ".claude.json"),
					`{"numStartups":7,"theme":"dark","projects":{"`+root+`/data/workspace":{"allowedTools":["Bash"]}}}`, 0o644)
				rules := filepath.Join(root, "data", "workspace", ".claude", "rules")
				put(t, filepath.Join(rules, ".poseidon-managed"), "old.md\n", 0o644)
				put(t, filepath.Join(rules, "old.md"), "old\n", 0o444)
				put(t, filepath.Join(rules, "mine.md"), "a rule the user wrote\n", 0o644)
			}},
		{name: "compact-off", token: "oat",
			cfg: agentconfig.Config{AgentMode: "build", User: agentconfig.User{NotifyTerminal: true, DisableAutoCompact: true}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			want, err := os.ReadFile(filepath.Join("testdata", tc.name+".golden"))
			if err != nil {
				t.Fatal(err)
			}
			root := t.TempDir()
			for p, b := range fixturePacks {
				put(t, filepath.Join(root, "packs", p), b, 0o644)
			}
			data, home := filepath.Join(root, "data"), filepath.Join(root, "home")
			env := Env{DataDir: data, Home: home, ConfigDir: filepath.Join(data, ".claude"), OAuthToken: tc.token}
			put(t, filepath.Join(data, "workspace", ".mcp.json"), `{"mcpServers":{"playwright":{},"Example":{}}}`, 0o644)
			put(t, filepath.Join(env.ConfigDir, ".credentials.json"), "{}", 0o600)
			put(t, filepath.Join(home, ".claude", ".credentials.json"), "{}", 0o600)
			if tc.prepare != nil {
				tc.prepare(t, root)
			}
			cfg := tc.cfg
			cfg.Harness, cfg.Workspace = "claude", filepath.Join(data, "workspace")
			cfg.Skills, cfg.Rules = layoutOf(t, filepath.Join(root, "packs"))
			if tc.memory {
				cfg.MemoryDir = filepath.Join(data, ".poseidon", "memory")
			}
			// A second render, as a restarted pod runs it, must change nothing.
			for range 2 {
				if err := Render(cfg, env); err != nil {
					t.Fatal(err)
				}
				if got := dumpTree(t, root); got != string(want) {
					t.Fatalf("rendered tree differs from testdata/%s.golden:\n%s", tc.name, got)
				}
			}
		})
	}
}

func TestRender_PreApprovesAPIKey(t *testing.T) {
	type responses struct {
		Approved []string `json:"approved"`
		Rejected []string `json:"rejected"`
	}
	for _, tc := range []struct {
		name     string
		apiKey   string
		seedJSON string
		want     *responses
	}{
		{
			name:   "long key writes last 20 chars",
			apiKey: "  test-anthropic-key-prefix-1234567890abcdefghij  ",
			want:   &responses{Approved: []string{"1234567890abcdefghij"}, Rejected: []string{}},
		},
		{
			name:   "short key writes full trimmed value",
			apiKey: " short-api-key\n",
			want:   &responses{Approved: []string{"short-api-key"}, Rejected: []string{}},
		},
		{
			name:     "preserves existing entries and promotes rejected key",
			apiKey:   "test-anthropic-key-prefix-1234567890abcdefghij",
			seedJSON: `{"customApiKeyResponses":{"approved":["existing-approved-01"],"rejected":["1234567890abcdefghij","other-rejected-00001"]}}`,
			want:     &responses{Approved: []string{"existing-approved-01", "1234567890abcdefghij"}, Rejected: []string{"other-rejected-00001"}},
		},
		{
			name:   "empty key leaves customApiKeyResponses absent",
			apiKey: "",
			want:   nil,
		},
		{
			name:     "empty key preserves existing customApiKeyResponses",
			apiKey:   "   ",
			seedJSON: `{"customApiKeyResponses":{"approved":["kept-approved-000001"],"rejected":["kept-rejected-000001"]}}`,
			want:     &responses{Approved: []string{"kept-approved-000001"}, Rejected: []string{"kept-rejected-000001"}},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			data, home := filepath.Join(root, "data"), filepath.Join(root, "home")
			envMap := map[string]string{
				"DATA_DIR":          data,
				"HOME":              home,
				"CLAUDE_CONFIG_DIR": filepath.Join(data, ".claude"),
				"ANTHROPIC_API_KEY": tc.apiKey,
			}
			env := EnvFrom(func(k string) string { return envMap[k] })
			targets := []string{
				filepath.Join(data, "agent", ".claude.json"),
				filepath.Join(env.ConfigDir, ".claude.json"),
			}
			if tc.seedJSON != "" {
				for _, p := range targets {
					put(t, p, tc.seedJSON, 0o644)
				}
			}
			cfg := agentconfig.Config{Harness: "claude", AgentMode: "build", Workspace: filepath.Join(data, "workspace")}
			for range 2 {
				if err := Render(cfg, env); err != nil {
					t.Fatal(err)
				}
				for _, p := range targets {
					b, err := os.ReadFile(p)
					if err != nil {
						t.Fatal(err)
					}
					var doc struct {
						CustomAPIKeyResponses *responses `json:"customApiKeyResponses"`
					}
					if err := json.Unmarshal(b, &doc); err != nil {
						t.Fatalf("%s: %v", p, err)
					}
					if !reflect.DeepEqual(doc.CustomAPIKeyResponses, tc.want) {
						t.Fatalf("%s: got %+v, want %+v", p, doc.CustomAPIKeyResponses, tc.want)
					}
				}
			}
		})
	}
}

func TestSkipWizard_MCPApproval(t *testing.T) {
	for _, tc := range []struct {
		name        string
		mcpJSON     string
		autoApprove bool
		wantAll     bool
		wantServers []any
	}{
		{name: "no .mcp.json approves all", wantAll: true, wantServers: []any{}},
		{name: "rendered servers are approved", mcpJSON: `{"mcpServers":{"b":{},"a":{}}}`, autoApprove: true,
			wantAll: true, wantServers: []any{"a", "b"}},
		{name: "stale file after a failed render approves none", mcpJSON: `{"mcpServers":{"a":{}}}`,
			wantServers: []any{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ws, data := t.TempDir(), t.TempDir()
			if tc.mcpJSON != "" {
				if err := os.WriteFile(filepath.Join(ws, ".mcp.json"), []byte(tc.mcpJSON), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			env := Env{DataDir: data, ConfigDir: filepath.Join(data, ".claude")}
			if err := skipWizard(ws, tc.autoApprove, env); err != nil {
				t.Fatal(err)
			}
			b, err := os.ReadFile(filepath.Join(env.ConfigDir, ".claude.json"))
			if err != nil {
				t.Fatal(err)
			}
			var state struct {
				Projects map[string]map[string]any `json:"projects"`
			}
			if err := json.Unmarshal(b, &state); err != nil {
				t.Fatal(err)
			}
			proj := state.Projects[ws]
			if proj["enableAllProjectMcpServers"] != tc.wantAll || !reflect.DeepEqual(proj["enabledMcpjsonServers"], tc.wantServers) {
				t.Errorf("got enableAll=%v servers=%v, want %v %v", proj["enableAllProjectMcpServers"],
					proj["enabledMcpjsonServers"], tc.wantAll, tc.wantServers)
			}
		})
	}
}

package main

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"github.com/RapidataAI/poseidon-core/pkg/packs"
)

// withEnv sets env vars for the duration of a test, restoring after.
func withEnv(t *testing.T, kv map[string]string) {
	t.Helper()
	for k, v := range kv {
		t.Setenv(k, v)
	}
}

// captureMCP installs a harness whose render-mcp saves the servers it is handed, and returns that file.
func captureMCP(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	dir := filepath.Join(root, "stub")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(root, "servers.json")
	if err := os.WriteFile(filepath.Join(dir, "harness.json"), []byte("{}"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "render-mcp"), []byte("#!/bin/sh\ncat > '"+out+"'\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	withEnv(t, map[string]string{"POSEIDON_HARNESSES_DIR": root, "POSEIDON_HARNESS": "stub"})
	return out
}

func serverIDs(t *testing.T, path string) []string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("render-mcp got nothing: %v", err)
	}
	var servers []struct{ ID string }
	if err := json.Unmarshal(b, &servers); err != nil {
		t.Fatalf("render-mcp got %s: %v", b, err)
	}
	ids := []string{}
	for _, s := range servers {
		ids = append(ids, s.ID)
	}
	sort.Strings(ids)
	return ids
}

// pinServers stands in for assemble: the org pack's servers and a user's.
func pinServers(t *testing.T, dataDir string) {
	t.Helper()
	var st status
	for _, dir := range []string{"../../pkg/mcpspec/testdata/org", "../../pkg/mcpspec/mcpspectest/user"} {
		files, _ := filepath.Glob(filepath.Join(dir, "*.yaml"))
		for _, f := range files {
			abs, _ := filepath.Abs(f)
			st.MCP = append(st.MCP, packs.InstalledMCP{ID: strings.TrimSuffix(filepath.Base(f), ".yaml"), Path: abs})
		}
	}
	if err := writeStatus(dataDir, st); err != nil {
		t.Fatal(err)
	}
}

func TestMCPConfig_ServerSelection(t *testing.T) {
	dataDir := t.TempDir()
	home := t.TempDir()
	pinServers(t, dataDir)
	rendered := captureMCP(t)
	// The browser module's image source stands in for its mount.
	modules := t.TempDir()
	browser, _ := filepath.Abs("../../gateway/modules/browser/image")
	if err := os.Symlink(browser, filepath.Join(modules, "browser")); err != nil {
		t.Fatal(err)
	}

	withEnv(t, map[string]string{
		"DATA_DIR":                       dataDir,
		"HOME":                           home,
		"POSEIDON_MODULES_ROOT":          modules,
		"POSEIDON_MODULES":               "browser",
		"POSEIDON_DISABLE_EXAMPLE_MCP":   "0",
		"POSEIDON_DISABLE_ACME_DOCS_MCP": "0",
		"ACME_DOCS_API_KEY":              "phk",
		"POSEIDON_GATEWAY_URL":           "http://gateway.poseidon/",
		"POSEIDON_AUTH_TOKEN":            "vessel-bearer",
	})
	auto, err := mcpConfig()
	if err != nil {
		t.Fatalf("mcpConfig: %v", err)
	}
	if !auto {
		t.Error("autoApprove should be true when servers present")
	}
	got := serverIDs(t, rendered)
	// the browser module's playwright, the org pack's Example and acme-docs, and the user pack's brokered servers.
	want := []string{"Example", "gdrive", "playwright", "acme-docs", "slack", "example-mail"}
	sort.Strings(want)
	if len(got) != len(want) {
		t.Fatalf("keys=%v want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("keys=%v want %v", got, want)
		}
	}
	env, err := os.ReadFile(filepath.Join(dataDir, ".poseidon-boot.env"))
	if err != nil || !strings.Contains(string(env), "POSEIDON_MCP_AUTO_APPROVE='true'") {
		t.Errorf("env file %q (%v) does not auto-approve", env, err)
	}

	// The bearer-header servers keep the literal ${VAR} for the harness to expand at load time.
	// Substituting the value here would leave the raw key in a world-readable file on the PVC.
	mcp, err := os.ReadFile(rendered)
	if err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{"phk", "vessel-bearer"} {
		if strings.Contains(string(mcp), secret) {
			t.Errorf("render-mcp got the raw key %q; got:\n%s", secret, mcp)
		}
	}
	// The module's server runs from its own root, with Chromium's libraries for that process alone.
	for _, want := range []string{`"command":"` + modules + `/browser/libexec/browser-mcp"`,
		`"LD_LIBRARY_PATH":"` + modules + `/browser/lib"`} {
		if !strings.Contains(string(mcp), want) {
			t.Errorf("render-mcp missing %s; got:\n%s", want, mcp)
		}
	}
	for _, want := range []string{"${ACME_DOCS_API_KEY}", "${POSEIDON_AUTH_TOKEN}",
		"${POSEIDON_SESSION_KEY:-}", "http://gateway.poseidon/agent/mcp/example-mail", "http://gateway.poseidon/agent/mcp/slack"} {
		if !strings.Contains(string(mcp), want) {
			t.Errorf("render-mcp missing env reference %q; got:\n%s", want, mcp)
		}
	}
}

// With every server off, render-mcp still runs, on an empty list, so it can drop a stale config.
func TestMCPConfig_AllDisabled(t *testing.T) {
	dataDir := t.TempDir()
	pinServers(t, dataDir)
	rendered := captureMCP(t)
	withEnv(t, map[string]string{
		"DATA_DIR":                          dataDir,
		"HOME":                              t.TempDir(),
		"POSEIDON_DISABLE_EXAMPLE_MCP":      "1",
		"POSEIDON_DISABLE_ACME_DOCS_MCP":    "1",
		"POSEIDON_DISABLE_EXAMPLE_MAIL_MCP": "1",
		"POSEIDON_DISABLE_SLACK_MCP":        "1",
		"ACME_DOCS_API_KEY":                 "",
		"POSEIDON_GATEWAY_URL":              "",
	})
	auto, err := mcpConfig()
	if err != nil {
		t.Fatal(err)
	}
	if auto {
		t.Error("autoApprove should be false with no servers")
	}
	if b, err := os.ReadFile(rendered); err != nil || strings.TrimSpace(string(b)) != "[]" {
		t.Errorf("render-mcp got %q (%v), want []", b, err)
	}
}

// Only a render that ran says so: a missing or failing render-mcp neither auto-approves nor moves the revision.
func TestMCPConfig_State(t *testing.T) {
	for _, tc := range []struct {
		name, script, state string
		auto, revision, err bool
	}{
		{"rendered", "#!/bin/sh\ncat >/dev/null\n", mcpRendered, true, true, false},
		{"no render-mcp", "", mcpUnsupported, false, false, false},
		{"render-mcp fails", "#!/bin/sh\nexit 3\n", mcpFailed, false, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dataDir, root := t.TempDir(), t.TempDir()
			pinServers(t, dataDir)
			dir := filepath.Join(root, "stub")
			if err := os.MkdirAll(dir, 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, "harness.json"), []byte("{}"), 0o644); err != nil {
				t.Fatal(err)
			}
			if tc.script != "" {
				if err := os.WriteFile(filepath.Join(dir, "render-mcp"), []byte(tc.script), 0o755); err != nil {
					t.Fatal(err)
				}
			}
			withEnv(t, map[string]string{"DATA_DIR": dataDir, "HOME": t.TempDir(), "POSEIDON_HARNESSES_DIR": root,
				"POSEIDON_HARNESS": "stub", "POSEIDON_DISABLE_EXAMPLE_MCP": "0"})
			auto, err := mcpConfig()
			if errors.Is(err, errMCPRenderFailed) != tc.err || (err != nil && !tc.err) {
				t.Fatalf("mcpConfig: %v", err)
			}
			state, _ := os.ReadFile(filepath.Join(dataDir, ".poseidon", mcpStateFile))
			_, revErr := os.Stat(filepath.Join(dataDir, ".poseidon", mcpRevisionFile))
			if auto != tc.auto || strings.TrimSpace(string(state)) != tc.state || (revErr == nil) != tc.revision {
				t.Errorf("auto %v state %q revision %v; want %v %q %v", auto, state, revErr == nil, tc.auto, tc.state, tc.revision)
			}
		})
	}
}

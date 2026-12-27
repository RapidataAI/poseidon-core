package settings

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/RapidataAI/poseidon-core/pkg/mcpspec"
)

// The browser module's server plus the org pack's and a user's oauth ones render the .mcp.json Claude
// Code has always read; no servers removes it.
func TestRenderMCP(t *testing.T) {
	var servers []mcpspec.Server
	for _, dir := range []string{"../../../../gateway/modules/browser/image/mcp", "../../../../pkg/mcpspec/testdata/org", "../../../../pkg/mcpspec/mcpspectest/user"} {
		files, _ := filepath.Glob(filepath.Join(dir, "*.yaml"))
		for _, f := range files {
			b, err := os.ReadFile(f)
			if err != nil {
				t.Fatal(err)
			}
			s, err := mcpspec.Parse(strings.TrimSuffix(filepath.Base(f), ".yaml"), b)
			if err != nil {
				t.Fatal(err)
			}
			servers = append(servers, s.Proxied().Expand(map[string]string{
				"MODULE":               "/opt/poseidon-modules/browser",
				"POSEIDON_GATEWAY_URL": "https://gw.example",
			}))
		}
	}
	if len(servers) != 6 {
		t.Fatalf("want today's 6 servers, got %d", len(servers))
	}
	env := Env{DataDir: t.TempDir()}
	path := filepath.Join(env.DataDir, "workspace", ".mcp.json")
	if err := RenderMCP(servers, env); err != nil {
		t.Fatal(err)
	}
	got, _ := os.ReadFile(path)
	want, err := os.ReadFile("testdata/mcp.golden")
	if err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(string(got)) != strings.TrimSpace(string(want)) {
		t.Errorf(".mcp.json:\n got: %s\nwant: %s", got, want)
	}
	if err := RenderMCP(nil, env); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Errorf("no servers must remove .mcp.json, stat = %v", err)
	}
}

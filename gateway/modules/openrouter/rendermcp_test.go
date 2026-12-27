package openrouter

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

// render-mcp writes the pack's servers into opencode.json's mcp key, byte-identical to the golden, and keeps the rest.
func TestRenderMCP(t *testing.T) {
	if _, err := exec.LookPath("jq"); err != nil {
		t.Skip("jq not installed")
	}
	script, err := filepath.Abs("image/harnesses/opencode/render-mcp")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ servers, want string }{
		{"testdata/mcp-servers.json", "testdata/mcp.golden"},
		{"", ""},
	} {
		data := t.TempDir()
		cfg := filepath.Join(data, ".opencode", "config", "opencode.json")
		if err := os.MkdirAll(filepath.Dir(cfg), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(cfg, []byte(`{"model":"m"}`), 0o644); err != nil {
			t.Fatal(err)
		}
		in, want := []byte("[]"), []byte("{}")
		if tc.servers != "" {
			in, _ = os.ReadFile(tc.servers)
			want, _ = os.ReadFile(tc.want)
		}
		cmd := exec.Command("bash", script)
		cmd.Env, cmd.Stdin = append(os.Environ(), "DATA_DIR="+data), bytes.NewReader(in)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%s: %v\n%s", tc.servers, err, out)
		}
		raw, _ := os.ReadFile(cfg)
		var got struct {
			Model string          `json:"model"`
			MCP   json.RawMessage `json:"mcp"`
		}
		if err := json.Unmarshal(raw, &got); err != nil {
			t.Fatal(err)
		}
		var compact bytes.Buffer
		if err := json.Compact(&compact, got.MCP); err != nil {
			t.Fatal(err)
		}
		if got.Model != "m" || compact.String() != string(bytes.TrimSpace(want)) {
			t.Errorf("%s: model %q, mcp:\n%s\nwant:\n%s", tc.servers, got.Model, compact.String(), want)
		}
	}
}

// provider-config keeps enabled_providers an allowlist and renders an endpoint as OpenCode's provider block,
// its key as an env reference so it stays off the PVC.
func TestProviderConfig(t *testing.T) {
	if _, err := exec.LookPath("jq"); err != nil {
		t.Skip("jq not installed")
	}
	script, err := filepath.Abs("image/bin/poseidon-opencode-deliver.sh")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ providers, want string }{
		{"", `{"enabled_providers":["openrouter"]}`},
		{`[{"id":"local","baseURL":"http://vllm:8000/v1","apiKeyEnv":"OPENCODE_PROVIDER_KEY_LOCAL",` +
			`"models":[{"id":"q","name":"Q","contextLength":131072,"outputLength":8192},{"id":"r"}]}]`,
			`{"enabled_providers":["openrouter","local"],"provider":{"local":{"npm":"@ai-sdk/openai-compatible",` +
				`"name":"local","options":{"baseURL":"http://vllm:8000/v1","apiKey":"{env:OPENCODE_PROVIDER_KEY_LOCAL}"},` +
				`"models":{"q":{"name":"Q","limit":{"context":131072,"output":8192}},"r":{"name":"r"}}}}}`},
	} {
		cmd := exec.Command("bash", script, "provider-config")
		cmd.Env = append(os.Environ(), "POSEIDON_OPENCODE_PROVIDERS="+tc.providers)
		out, err := cmd.Output()
		if err != nil || string(bytes.TrimSpace(out)) != tc.want {
			t.Errorf("%s: %v\n%s\nwant\n%s", tc.providers, err, out, tc.want)
		}
	}
}

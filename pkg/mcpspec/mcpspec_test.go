package mcpspec

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func load(t *testing.T, dirs ...string) []Server {
	t.Helper()
	var out []Server
	for _, dir := range dirs {
		files, _ := filepath.Glob(filepath.Join(dir, "*.yaml"))
		for _, f := range files {
			b, err := os.ReadFile(f)
			if err != nil {
				t.Fatal(err)
			}
			s, err := Parse(strings.TrimSuffix(filepath.Base(f), ".yaml"), b)
			if err != nil {
				t.Fatal(err)
			}
			out = append(out, s)
		}
	}
	return out
}

func TestParse(t *testing.T) {
	s, err := Parse("sentry", []byte("command: npx -y @sentry/mcp-server@0.42.0\nenv: {SENTRY_ACCESS_TOKEN: \"${SENTRY_ACCESS_TOKEN}\"}\n"))
	if err != nil || s.Command != "npx" || len(s.Args) != 2 || s.Args[1] != "@sentry/mcp-server@0.42.0" {
		t.Fatalf("Parse = %+v, %v", s, err)
	}
	s, err = Parse("acmemcp", []byte("url: https://mcp.example.com/mcp\nauth: oauth\n"))
	if err != nil || s.Type != "http" || s.Auth != "oauth" {
		t.Fatalf("Parse = %+v, %v", s, err)
	}
	s, err = Parse("gmail", []byte("url: https://x/mcp\nauth: oauth\ntools: {allow: [get_, create_draft], unheld: [create_draft]}\n"))
	if err != nil || !s.UnheldTool("create_draft") || s.UnheldTool("create_draft_x") || s.UnheldTool("get_thread") {
		t.Fatalf("Parse = %+v, %v; want create_draft, exactly, unheld", s, err)
	}
	for id, body := range map[string]string{
		"both":        "command: x\nurl: https://x\n",
		"neither":     "args: [a]\n",
		"unknown":     "url: https://x\ncolour: red\n",
		"bad id!":     "url: https://x\n",
		"stdtype":     "command: x\ntype: http\n",
		"oauthcl":     "command: x\nauth: oauth\n",
		"oauthhttp":   "url: http://10.0.0.1/mcp\nauth: oauth\n",
		"oauthvar":    "url: https://x/mcp\nauth: oauth\noauth: {tokenURL: \"${T}\"}\n",
		"toolsnoauth": "url: https://x\ntools: {allow: [a]}\n",
		"unheldout":   "url: https://x/mcp\nauth: oauth\ntools: {allow: [get_], unheld: [send_message]}\n",
		"changes":     "url: https://x/mcp\nauth: oauth\n",
		"paramstate":  "url: https://x/mcp\nauth: oauth\noauth: {authorizeParams: {state: x}}\n",
		"paramredir":  "url: https://x/mcp\nauth: oauth\noauth: {authorizeParams: {redirect_uri: https://evil}}\n",
	} {
		if _, err := Parse(id, []byte(body)); err == nil {
			t.Errorf("Parse(%q) accepted %q", id, body)
		}
	}
	if s, err := ParseLenient("newer", []byte("url: https://x\ncolour: red\n")); err != nil || s.URL != "https://x" {
		t.Errorf("ParseLenient dropped a server over an unknown key: %+v, %v", s, err)
	}
	if _, err := ParseLenient("both", []byte("command: x\nurl: https://x\n")); err == nil {
		t.Error("ParseLenient accepted an invalid server")
	}
}

func TestEnabled(t *testing.T) {
	env := map[string]string{"ACME_DOCS_API_KEY": "k", "POSEIDON_DISABLE_PLAYWRIGHT_MCP": "1"}
	get := func(k string) string { return env[k] }
	byID := map[string]Server{}
	for _, s := range load(t, "../../gateway/modules/browser/image/mcp", "testdata/org", "mcpspectest/user") {
		byID[s.ID] = s
	}
	for id, want := range map[string]bool{"acme-docs": true, "playwright": false, "Example": true} {
		if got := byID[id].Enabled(get); got != want {
			t.Errorf("%s enabled = %v, want %v", id, got, want)
		}
	}
	env["POSEIDON_DISABLE_EXAMPLE_MCP"] = "1"
	if byID["Example"].Enabled(get) {
		t.Error("the default opt-out var is POSEIDON_DISABLE_<ID>_MCP")
	}
}

func TestExpandKeepsCredentialsLiteral(t *testing.T) {
	s := Server{ID: "x", URL: "${POSEIDON_GATEWAY_URL}/m", Headers: map[string]string{"Authorization": "Bearer ${POSEIDON_AUTH_TOKEN}"}}
	got := s.Expand(map[string]string{"POSEIDON_GATEWAY_URL": "https://gw"})
	if got.URL != "https://gw/m" || got.Headers["Authorization"] != "Bearer ${POSEIDON_AUTH_TOKEN}" {
		t.Errorf("Expand = %+v", got)
	}
	if s.URL != "${POSEIDON_GATEWAY_URL}/m" {
		t.Error("Expand must not modify its receiver's maps or fields")
	}
}

func TestAllowTool(t *testing.T) {
	byID := map[string]Server{}
	for _, s := range load(t, "mcpspectest/user") {
		byID[s.ID] = s
	}
	for _, c := range []struct {
		id, tool string
		ok       bool
	}{
		{"slack", "slack_search_messages", true}, {"slack", "search_channels", true},
		{"slack", "slack_send_message", false}, {"example-mail", "list_threads", true},
		{"example-mail", "send_draft", false}, {"gdrive", "search_files", true},
		{"gdrive", "download_file_content", true}, {"gdrive", "create_file", false},
	} {
		if got := byID[c.id].AllowTool(c.tool); got != c.ok {
			t.Errorf("%s.AllowTool(%s) = %v", c.id, c.tool, got)
		}
	}
	if p := byID["gdrive"].OAuth.AuthorizeParams; p["access_type"] != "offline" || p["prompt"] != "consent" {
		t.Errorf("gdrive authorizeParams = %v", p)
	}
	if !(Server{ID: "acmemcp", Auth: "oauth"}).AllowTool("anything") {
		t.Error("no allow-list means every tool")
	}
}

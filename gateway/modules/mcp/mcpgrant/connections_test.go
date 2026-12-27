package mcpgrant

import "testing"

// The callback redirects to a connect's return path, so only a path on this origin may survive.
func TestDashboardPath(t *testing.T) {
	for in, want := range map[string]string{
		"/chat/cht_1?pane=2":       "/chat/cht_1?pane=2",
		"":                         "",
		"//evil.example":           "",
		"/\\evil.example":          "",
		"https://evil.example/x":   "",
		"chat/cht_1":               "",
		"/settings/mcp-servers?x=": "",
	} {
		if got := dashboardPath(in); got != want {
			t.Errorf("dashboardPath(%q) = %q, want %q", in, got, want)
		}
	}
}

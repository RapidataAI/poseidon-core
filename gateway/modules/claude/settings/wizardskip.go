package settings

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
)

// skipWizard writes only local UI state (onboarding seen, project trust, MCP enablement) to both
// files Claude may read; the onboarding counters keep existing values, the MCP keys follow this boot.
// A stale .mcp.json a failed render-mcp left behind (autoApprove off) gets no server approved.
func skipWizard(workspace string, autoApprove bool, e Env) error {
	enabledMCP := readEnabledMCPServers(filepath.Join(workspace, ".mcp.json"))
	autoApprove = autoApprove || len(enabledMCP) == 0
	if !autoApprove {
		enabledMCP = []string{}
	}
	targets := []string{
		filepath.Join(e.DataDir, "agent", ".claude.json"), // boot pre links $HOME/.claude.json here
		filepath.Join(e.ConfigDir, ".claude.json"),
	}
	for _, target := range targets {
		if err := applyWizardSkip(target, workspace, autoApprove, enabledMCP, e.APIKey); err != nil {
			return fmt.Errorf("%s: %w", target, err)
		}
	}
	slog.Info("poseidon-claude: wizard-skip state pre-populated", "mcp", enabledMCP)
	return nil
}

// readEnabledMCPServers returns the sorted mcpServers keys from an .mcp.json,
// mirroring `jq '.mcpServers // {} | keys'` (jq keys are sorted). Missing or
// malformed file → empty list, never an error (best-effort like the bash).
func readEnabledMCPServers(mcpPath string) []string {
	b, err := os.ReadFile(mcpPath)
	if err != nil {
		return []string{}
	}
	var doc struct {
		MCPServers map[string]json.RawMessage `json:"mcpServers"`
	}
	if err := json.Unmarshal(b, &doc); err != nil {
		return []string{}
	}
	keys := make([]string, 0, len(doc.MCPServers))
	for k := range doc.MCPServers {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// jqDefault reports whether a jq `//` default should apply: the value is
// missing, JSON null, or boolean false.
func jqDefault(m map[string]any, key string) bool {
	v, ok := m[key]
	if !ok || v == nil {
		return true
	}
	b, isBool := v.(bool)
	return isBool && !b
}

func applyWizardSkip(target, projectDir string, autoApprove bool, enabledMCP []string, apiKey string) error {
	state := map[string]any{}
	if b, err := os.ReadFile(target); err == nil && len(b) > 0 {
		if err := json.Unmarshal(b, &state); err != nil {
			// A corrupt state file is reset rather than failing the boot, matching
			// the bash `[[ -f ]] || echo '{}'` tolerance for a missing/empty file.
			state = map[string]any{}
		}
	}

	if jqDefault(state, "numStartups") {
		state["numStartups"] = 1
	}
	if jqDefault(state, "hasCompletedOnboarding") {
		state["hasCompletedOnboarding"] = true
	}
	// Stops cold-resume auto-compaction (ignores CLAUDE_CODE_IDLE_COMPACT_MIN_TOKENS) and resume dialogs.
	state["resumeReturnDismissed"] = true
	approveAPIKey(state, apiKey)

	// projects[projectDir]: preserve any existing per-project keys, force the
	// four wizard-skip keys (enabledMcpjsonServers refreshed to current .mcp.json).
	projects := asMap(state["projects"])
	proj := asMap(projects[projectDir])
	proj["hasTrustDialogAccepted"] = true
	proj["hasCompletedProjectOnboarding"] = true
	proj["enableAllProjectMcpServers"] = autoApprove
	proj["enabledMcpjsonServers"] = enabledMCP
	projects[projectDir] = proj
	state["projects"] = projects

	out, err := json.MarshalIndent(state, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		return err
	}
	// Renamed into place: a claude starting while this runs would read a truncated file as corrupt.
	tmp := target + ".poseidon-tmp"
	if err := os.WriteFile(tmp, append(out, '\n'), 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, target)
}

// asMap coerces a decoded JSON value to a map, returning a fresh map when the
// value is absent or not an object (mirrors jq's `(... // {})`).
func asMap(v any) map[string]any {
	if m, ok := v.(map[string]any); ok {
		return m
	}
	return map[string]any{}
}

// approveAPIKey records the last 20 chars of ANTHROPIC_API_KEY in customApiKeyResponses.approved
// so Claude Code skips the custom API key confirmation dialog at startup.
func approveAPIKey(state map[string]any, rawKey string) {
	suffix := extractAPIKeySuffix(rawKey)
	if suffix == "" {
		return
	}
	responses := asMap(state["customApiKeyResponses"])
	approved := asStringSlice(responses["approved"])
	if !slices.Contains(approved, suffix) {
		approved = append(approved, suffix)
	}
	rejected := slices.DeleteFunc(asStringSlice(responses["rejected"]), func(s string) bool {
		return s == suffix
	})
	responses["approved"] = approved
	responses["rejected"] = rejected
	state["customApiKeyResponses"] = responses
}

func extractAPIKeySuffix(key string) string {
	rs := []rune(strings.TrimSpace(key))
	if len(rs) <= 20 {
		return string(rs)
	}
	return string(rs[len(rs)-20:])
}

func asStringSlice(v any) []string {
	raw, ok := v.([]any)
	if !ok {
		return []string{}
	}
	out := make([]string, 0, len(raw))
	for _, item := range raw {
		if s, ok := item.(string); ok {
			out = append(out, s)
		}
	}
	return out
}

package settings

import (
	_ "embed"
	"encoding/json"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/RapidataAI/poseidon-core/pkg/agentconfig"
)

// hooksJSON maps Claude Code's hook events onto poseidon-event, for a vessel with dashboard questions.
//
//go:embed hooks.json
var hooksJSON []byte

// waitingMatcher is the tool matcher whose calls make a turn.waiting; without dashboard questions (a local
// vessel) AskUserQuestion is one, as Claude Code's own question waits in the pane.
const waitingMatcher = "ExitPlanMode"

// defaultAutoCompactWindow keeps 1M models off Claude Code's 400k rollout; Claude Code clamps to the model's window.
const defaultAutoCompactWindow = 1_000_000

// Claude Code's built-ins that publish outside the deployment or stand in for a Poseidon feature are off in
// every vessel; a command only a person can type stays (docs/design/harness-contract.md#built-ins).
var (
	offTools = []string{"CronCreate", "CronDelete", "CronList", "PublishPlugin", "PushNotification", "RemoteTrigger",
		"SavePlugin", "ShareOnboardingGuide"}
	offSkills = []string{"claude-approvals", "init", "insights", "plugin-authoring", "schedule", "ship-local", "steward",
		"update-config"}
	offMCPServers = []string{"claude-artifacts"}
)

// terminalNotifyHook is the terminal-notify command a user can switch off.
const terminalNotifyHook = "poseidon-terminal-notify-hook.sh"

// writeSettings writes settings.json to both paths Claude Code may read: CLAUDE_CONFIG_DIR for the
// pane, $HOME/.claude for a bare `claude`.
func writeSettings(cfg agentconfig.Config, e Env) error {
	env := map[string]string{}
	maps.Copy(env, otelEnv(cfg.OTel))
	hooks, err := hooksFor(cfg)
	if err != nil {
		return err
	}
	body := map[string]any{
		"enableAllProjectMcpServers":        cfg.AutoApproveMCP,
		"skipDangerousModePermissionPrompt": true,
		"env":                               env,
		// The gateway's memory module dreams; Claude Code's own pass would race its sync.
		"autoDreamEnabled": false,
		"hooks":            hooks,
		"statusLine": map[string]string{"type": "command",
			"command": `"${POSEIDON_BIN:-/opt/poseidon/bin}"/poseidon-statusline.sh`},
	}
	if cfg.MemoryDir != "" {
		body["autoMemoryDirectory"] = cfg.MemoryDir
	}
	applyUserSettings(body, env, cfg.User)
	perms := map[string]any{"deny": denyTools(cfg.Profile)}
	if cfg.AgentMode == "plan" {
		perms["defaultMode"] = "plan"
	}
	body["permissions"] = perms
	overrides := map[string]string{}
	for _, s := range offSkills {
		overrides[s] = "off"
	}
	body["skillOverrides"] = overrides
	denied := make([]map[string]string, 0, len(offMCPServers))
	for _, s := range offMCPServers {
		denied = append(denied, map[string]string{"serverName": s})
	}
	body["deniedMcpServers"] = denied
	out, err := json.MarshalIndent(body, "", "  ")
	if err != nil {
		return err
	}
	out = append(out, '\n')
	for _, dir := range []string{e.ConfigDir, filepath.Join(e.Home, ".claude")} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(dir, "settings.json"), out, 0o644); err != nil {
			return err
		}
	}
	slog.Info("poseidon-claude: settings written",
		"mode", cfg.AgentMode, "dashboardQuestions", cfg.DashboardQuestions,
		"outputStyle", cfg.User.OutputStyle, "notifyTerminal", cfg.User.NotifyTerminal,
		"disableAutoCompact", cfg.User.DisableAutoCompact, "autoCompactWindow", cfg.User.AutoCompactWindow,
		"progressUpdates", cfg.User.ProgressUpdates,
		"agentTelemetry", cfg.OTel != nil)
	return nil
}

// hooksFor is the hooks block of settings.json, without the terminal notification the owner switched off.
func hooksFor(cfg agentconfig.Config) (map[string]any, error) {
	hooks, err := Hooks(cfg.DashboardQuestions)
	if err != nil {
		return nil, err
	}
	if !cfg.User.NotifyTerminal {
		dropHook(hooks, terminalNotifyHook)
	}
	return hooks, nil
}

// Hooks is hooks.json, with AskUserQuestion waiting in the pane when the vessel has no dashboard questions.
func Hooks(dashboardQuestions bool) (map[string]any, error) {
	var hooks map[string]any
	if err := json.Unmarshal(hooksJSON, &hooks); err != nil {
		return nil, err
	}
	if !dashboardQuestions {
		for _, event := range []string{"PreToolUse", "PostToolUse"} {
			groups, _ := hooks[event].([]any)
			for _, g := range groups {
				if gm, _ := g.(map[string]any); gm["matcher"] == waitingMatcher {
					gm["matcher"] = "AskUserQuestion|" + waitingMatcher
				}
			}
		}
	}
	return hooks, nil
}

// otelEnv exports the session's traces and log events (docs/design/agent-tracing.md); prompt, response
// and tool content only when asked for.
func otelEnv(o *agentconfig.OTel) map[string]string {
	if o == nil || o.Endpoint == "" {
		return nil
	}
	env := map[string]string{
		"CLAUDE_CODE_ENABLE_TELEMETRY":        "1",
		"CLAUDE_CODE_ENHANCED_TELEMETRY_BETA": "1",
		"OTEL_TRACES_EXPORTER":                "otlp",
		"OTEL_LOGS_EXPORTER":                  "otlp",
		"OTEL_METRICS_EXPORTER":               "none",
		// Signal-specific only: OTEL_EXPORTER_OTLP_ENDPOINT would switch on pkg/obs in a Go binary run here.
		"OTEL_EXPORTER_OTLP_TRACES_PROTOCOL": "grpc",
		"OTEL_EXPORTER_OTLP_LOGS_PROTOCOL":   "grpc",
		"OTEL_EXPORTER_OTLP_TRACES_ENDPOINT": o.Endpoint,
		"OTEL_EXPORTER_OTLP_LOGS_ENDPOINT":   o.Endpoint,
		"OTEL_RESOURCE_ATTRIBUTES":           o.ResourceAttributes,
	}
	if o.CaptureContent {
		env["OTEL_LOG_USER_PROMPTS"] = "1"
		env["OTEL_LOG_ASSISTANT_RESPONSES"] = "1"
		env["OTEL_LOG_TOOL_CONTENT"] = "1"
		env["OTEL_LOG_TOOL_DETAILS"] = "1"
	}
	return env
}

// applyUserSettings sets outputStyle (boot post writes its file), the compaction keys and env, and the
// reminder that has Claude write a progress line after several tool calls without text.
func applyUserSettings(body map[string]any, env map[string]string, us agentconfig.User) {
	if us.OutputStyle != "" {
		body["outputStyle"] = us.OutputStyle
	}
	env["CLAUDE_CODE_SILENT_TURN_REMINDER"] = "0"
	if us.ProgressUpdates {
		env["CLAUDE_CODE_SILENT_TURN_REMINDER"] = "1"
	}
	if us.DisableAutoCompact {
		body["autoCompactEnabled"] = false
		env["DISABLE_AUTO_COMPACT"] = "1"
	}
	window := us.AutoCompactWindow
	if window == 0 && !us.DisableAutoCompact {
		window = defaultAutoCompactWindow
	}
	if window > 0 {
		body["autoCompactWindow"] = window
		env["CLAUDE_CODE_AUTO_COMPACT_WINDOW"] = strconv.Itoa(window)
	}
}

// dropHook removes every hook running command, and the groups and events it leaves empty.
func dropHook(hooks map[string]any, command string) {
	for event, groups := range hooks {
		list, _ := groups.([]any)
		kept := list[:0]
		for _, g := range list {
			gm, _ := g.(map[string]any)
			inner, _ := gm["hooks"].([]any)
			keptInner := inner[:0]
			for _, h := range inner {
				hm, _ := h.(map[string]any)
				if cmd, _ := hm["command"].(string); !strings.Contains(cmd, command) {
					keptInner = append(keptInner, h)
				}
			}
			if len(keptInner) > 0 {
				gm["hooks"] = keptInner
				kept = append(kept, gm)
			}
		}
		if len(kept) == 0 {
			delete(hooks, event)
		} else {
			hooks[event] = kept
		}
	}
}

// denyTools is permissions.deny: the built-ins every vessel turns off, plus a profile's own; a profile
// without the web loses Claude Code's web tools.
func denyTools(p *agentconfig.Profile) []string {
	deny := slices.Clone(offTools)
	if p == nil {
		return deny
	}
	deny = append(deny, p.DenyTools...)
	if !p.Web {
		deny = append(deny, "WebFetch", "WebSearch")
	}
	slices.Sort(deny)
	return slices.Compact(deny)
}

// removeStaleCredentials drops a login file left on the PVC when no OAuth token is mounted.
func removeStaleCredentials(e Env) {
	for _, dir := range []string{e.ConfigDir, filepath.Join(e.Home, ".claude")} {
		p := filepath.Join(dir, ".credentials.json")
		if err := os.Remove(p); err != nil && !os.IsNotExist(err) {
			slog.Warn("poseidon-claude: failed to remove stale credential file", "path", p, "error", err)
		}
	}
}

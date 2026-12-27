package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/RapidataAI/poseidon-core/pkg/agentconfig"
	"github.com/RapidataAI/poseidon-core/pkg/envutil"
	"github.com/RapidataAI/poseidon-core/pkg/packs"
)

// agentConfigFor is the harness-neutral config for this pod, from its env, its snapshot and the
// skills and rules assemble laid out.
func agentConfigFor(dataDir string, s *packs.Snapshot, lay layout) agentconfig.Config {
	cfg := agentconfig.Config{
		Harness:            os.Getenv("POSEIDON_HARNESS"),
		AgentMode:          getenvDefault("POSEIDON_AGENT_MODE", "build"),
		DashboardQuestions: os.Getenv("POSEIDON_DASHBOARD_QUESTIONS") == "1",
		AutoApproveMCP:     os.Getenv("POSEIDON_MCP_AUTO_APPROVE") == "true",
		MemoryDir:          memoryDirFromEnv(),
		User:               userSettingsFor(s),
		Workspace:          filepath.Join(dataDir, "workspace"),
		Skills:             append([]agentconfig.Skill{}, lay.skills...),
		Rules:              append([]agentconfig.Rule{}, lay.rules...),
	}
	if ep := os.Getenv("POSEIDON_AGENT_OTLP_ENDPOINT"); ep != "" {
		cfg.OTel = &agentconfig.OTel{Endpoint: ep, ResourceAttributes: os.Getenv("POSEIDON_AGENT_OTEL_RESOURCE_ATTRIBUTES"),
			CaptureContent: envutil.Bool("POSEIDON_AGENT_OTEL_CAPTURE_CONTENT")}
	}
	if s != nil && s.Profile != nil {
		cfg.Profile = &agentconfig.Profile{DenyTools: append([]string{}, s.Profile.Deny...), Web: s.Profile.Web}
	}
	return cfg
}

// userSettingsFor reads the snapshot's settings; a local boot without a snapshot keeps the defaults.
func userSettingsFor(s *packs.Snapshot) agentconfig.User {
	if s == nil || s.Settings == nil {
		return agentconfig.User{NotifyTerminal: true}
	}
	return agentconfig.User{
		OutputStyle: s.Settings.OutputStyle, NotifyTerminal: s.Settings.NotifyTerminal,
		DisableAutoCompact: s.Settings.DisableAutoCompact, AutoCompactWindow: int(s.Settings.AutoCompactWindow),
		ProgressUpdates: s.Settings.ProgressUpdates,
	}
}

// memoryDirFromEnv is the one directory every project in the vessel shares, since it is
// synced per person rather than per repository.
func memoryDirFromEnv() string {
	if mc := memoryConfigFromEnv(); !mc.disabled {
		return mc.dir
	}
	return ""
}

// renderAgentConfig writes cfg to the agent config file and runs the harness directory's
// render-settings with it on stdin and stage as its argument.
func renderAgentConfig(dataDir string, cfg agentconfig.Config, stage string) error {
	b, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return err
	}
	path := agentconfig.Path(dataDir)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(path, append(b, '\n'), 0o644); err != nil {
		return err
	}
	err = runHarnessScript(cfg.Harness, "render-settings", b, stage)
	if err != nil && !errors.Is(err, errNoHarnessScript) {
		return fmt.Errorf("render-settings: %w", err)
	}
	return nil
}

// writeUserSettingsFile records the user's settings for hooks other harnesses run
// (poseidon-output-style.sh, poseidon-terminal-notify-hook.sh), which cannot read the harness's own settings.
func writeUserSettingsFile(dataDir string, us agentconfig.User) error {
	dir := filepath.Join(dataDir, ".poseidon")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	body := fmt.Sprintf("outputStyle=%s\nnotifyTerminal=%t\n", us.OutputStyle, us.NotifyTerminal)
	return os.WriteFile(filepath.Join(dir, "user-settings"), []byte(body), 0o644)
}

// layout is what materialise installed, for the agent config.
type layout struct {
	skills []agentconfig.Skill
	rules  []agentconfig.Rule
}

// layoutOf lists the planned skills and every pack rule under its installed file name.
func layoutOf(ps []packs.Pack, plan packs.Plan) layout {
	var lay layout
	for _, s := range plan.Skills {
		lay.skills = append(lay.skills, agentconfig.Skill{Name: s.Name, Dir: s.Dir, Listed: packs.Listed(s.Frontmatter)})
	}
	for _, p := range ps {
		for _, r := range p.Rules {
			lay.rules = append(lay.rules,
				agentconfig.Rule{File: packs.RuleFile(p, r), Body: r.Body, User: p.Scope == packs.ScopeUser})
		}
	}
	slices.SortFunc(lay.rules, func(a, b agentconfig.Rule) int { return strings.Compare(a.File, b.File) })
	return lay
}

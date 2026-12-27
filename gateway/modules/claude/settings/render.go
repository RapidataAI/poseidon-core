// Package settings renders what Claude Code reads from poseidon-init's agent config: settings.json,
// the onboarding and trust state in .claude.json, and the .claude/skills and rules layout.
package settings

import (
	"fmt"
	"path/filepath"
	"slices"
	"strings"

	"github.com/RapidataAI/poseidon-core/pkg/agentconfig"
	"github.com/RapidataAI/poseidon-core/pkg/packs"
	"github.com/RapidataAI/poseidon-core/pkg/runspec"
)

// Env is where Claude Code keeps its state in this pod.
type Env struct {
	DataDir    string // DATA_DIR
	Home       string // HOME
	ConfigDir  string // CLAUDE_CONFIG_DIR
	OAuthToken string // CLAUDE_CODE_OAUTH_TOKEN
	APIKey     string // ANTHROPIC_API_KEY
}

// EnvFrom reads Env through getenv (an in-pod process env, not a deployment knob) with the image's defaults.
func EnvFrom(getenv func(string) string) Env {
	e := Env{
		DataDir:    getenv("DATA_DIR"),
		Home:       getenv("HOME"),
		ConfigDir:  getenv("CLAUDE_CONFIG_DIR"),
		OAuthToken: strings.TrimSpace(getenv("CLAUDE_CODE_OAUTH_TOKEN")),
		APIKey:     strings.TrimSpace(getenv("ANTHROPIC_API_KEY")),
	}
	if e.DataDir == "" {
		e.DataDir = runspec.DataDir
	}
	if e.Home == "" {
		e.Home = "/home/agent"
	}
	if e.ConfigDir == "" {
		e.ConfigDir = filepath.Join(e.DataDir, ".claude")
	}
	return e
}

// Render writes everything Claude Code needs at boot, before its pane starts.
func Render(cfg agentconfig.Config, env Env) error {
	if env.OAuthToken == "" {
		removeStaleCredentials(env)
	}
	if err := RenderContext(cfg, env); err != nil {
		return err
	}
	if err := writeSettings(cfg, env); err != nil {
		return fmt.Errorf("settings: %w", err)
	}
	if err := skipWizard(cfg.Workspace, cfg.AutoApproveMCP, env); err != nil {
		return fmt.Errorf("wizard-skip: %w", err)
	}
	return nil
}

// RenderContext lays out the listed skills as .claude/skills and copies the rules: Claude Code skips
// symlinked rules, and a user pack's rules go to the config dir.
func RenderContext(cfg agentconfig.Config, env Env) error {
	if len(cfg.Skills) == 0 && len(cfg.Rules) == 0 {
		return nil
	}
	var listed []packs.Installed
	for _, s := range cfg.Skills {
		if s.Listed {
			listed = append(listed, packs.Installed{Name: s.Name, Dir: s.Dir})
		}
	}
	slices.SortFunc(listed, func(a, b packs.Installed) int { return strings.Compare(a.Name, b.Name) })
	if err := packs.LinkSkills(listed, filepath.Join(cfg.Workspace, ".claude", "skills")); err != nil {
		return fmt.Errorf("link skills: %w", err)
	}
	project, user := map[string]string{}, map[string]string{}
	for _, r := range cfg.Rules {
		if r.User {
			user[r.File] = r.Body
		} else {
			project[r.File] = r.Body
		}
	}
	if err := packs.SyncRules(filepath.Join(cfg.Workspace, ".claude", "rules"), project); err != nil {
		return fmt.Errorf("project rules: %w", err)
	}
	if err := packs.SyncRules(filepath.Join(env.ConfigDir, "rules"), user); err != nil {
		return fmt.Errorf("user rules: %w", err)
	}
	return nil
}

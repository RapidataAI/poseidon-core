// Package operator is the Claude module's half of the operator: Claude Code driven through its tmux
// pane, and the repair of a vessel's Claude credential ref. A deployment's operator main installs both.
package operator

import (
	"strings"

	"github.com/RapidataAI/poseidon-core/pkg/harness"
)

// harnessID must equal the module's ID: the gateway stamps it on every Claude vessel's spec.harness.
const harnessID = "claude"

const wrapperBin = "${POSEIDON_BIN:-/opt/poseidon/bin}/poseidon-cli-claude.sh"

// Harness returns the claude harness.
func Harness() harness.Harness {
	return harness.Pane(harness.PaneSpec{
		Name: harnessID,
		Caps: map[harness.Capability]harness.Support{
			harness.Readiness: harness.Fallback, harness.Deliver: harness.Fallback, harness.Confirm: harness.Fallback,
			harness.Observe: harness.Fallback, harness.Transcript: harness.Fallback, harness.Resume: harness.Native,
			harness.Ask: harness.Fallback, harness.Configure: harness.Native,
		},
		Wrapper:      wrapperBin,
		ModelDefault: "${POSEIDON_MODEL:-claude-opus-5-5}",
		AgentRe:      "❯|bypass permissions",
		Composer:     harness.ComposerFilter,
		Chips:        []string{"Pastedtext", "Truncatedtext"},
		// A second C-c exits claude, so the fallback clears with C-u.
		ClearKey: "C-c",
		KillKeys: "C-u",
		// The folder-trust dialog opens with its cursor on "No, exit": an Enter there quits claude.
		Gate: &harness.PaneGate{Re: `Trust this folder\?`, Keys: "Down", Chosen: "❯ Yes, I trust this folder"},
		// Option 1 of ExitPlanMode's dialog is "Yes, proceed"; selecting it explicitly survives a moved cursor.
		Approve: func(s harness.Session) string { return harness.KeysScript(s, "1", "Enter") },
		Env:     routeToOpenRouter,
		Fork:    forkMarkScript,
		Rewind:  rewindMarkScript,
	})
}

// openRouterModelPrefix marks a model id whose backend is OpenRouter; the openrouter module claims it.
const openRouterModelPrefix = "openrouter/"

// routeToOpenRouter points Claude Code at OpenRouter when the model is an OpenRouter id.
func routeToOpenRouter(model string) []harness.EnvVar {
	if !strings.HasPrefix(model, openRouterModelPrefix) {
		return nil
	}
	return []harness.EnvVar{
		{Name: "POSEIDON_PROVIDER", Value: "openrouter"},
		{Name: "ANTHROPIC_BASE_URL", Value: "https://openrouter.ai/api"},
		{Name: "CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC", Value: "1"},
	}
}

// forkMarkScript names the source workdir for poseidon-cli-claude.sh, which forks it on first launch.
// Write-once, and never over a session's own conversation: the fork annotation outlives a lost disk.
func forkMarkScript(d harness.Delivery) string {
	q := harness.ShQuote
	wd := q(d.Session.Workdir)
	own := `"${CLAUDE_CONFIG_DIR:-/data/.claude}/projects/"` + q(projectSlug(d.Session.Workdir))
	return "mkdir -p " + wd + "\n" +
		"if [ ! -e " + wd + "/.poseidon-fork-from ] && ! ls " + own + "/*.jsonl >/dev/null 2>&1; then\n" +
		"printf '%s' " + q(d.ForkAt) + " > " + wd + "/.poseidon-fork-at\n" +
		"printf '%s' " + q(d.ForkFrom) + " > " + wd + "/.poseidon-fork-from\nfi\n"
}

// rewindMarkScript leaves the cut point poseidon-cli-claude.sh consumes on the pane's restart.
func rewindMarkScript(d harness.Delivery) string {
	wd := harness.ShQuote(d.Session.Workdir)
	return "mkdir -p " + wd + "\n" +
		"printf '%s' " + harness.ShQuote(d.RewindAt) + " > " + wd + "/.poseidon-rewind-at\n"
}

// projectSlug is the directory Claude Code keeps a cwd's transcripts in: all but [A-Za-z0-9] become '-'.
func projectSlug(cwd string) string {
	return strings.Map(func(r rune) rune {
		if 'a' <= r && r <= 'z' || 'A' <= r && r <= 'Z' || '0' <= r && r <= '9' {
			return r
		}
		return '-'
	}, cwd)
}

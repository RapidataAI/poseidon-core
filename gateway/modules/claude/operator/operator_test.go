package operator

import (
	"os/exec"
	"slices"
	"strings"
	"testing"

	"github.com/RapidataAI/poseidon-core/pkg/harness"
)

// Claude's pane spec: its wrapper and default model, the fork mark staged before a chat's session
// spawns, the rewind cut point, the plan dialog's keys and OpenRouter routing.
func TestHarness(t *testing.T) {
	h := Harness()
	if err := harness.Validate(h); err != nil {
		t.Fatal(err)
	}
	if f, ok := h.(harness.Forker); !ok || !f.Forks() {
		t.Error("claude must fork")
	}
	if r, ok := h.(harness.Rewinder); !ok || !r.Rewinds() {
		t.Error("claude must rewind")
	}
	chat := h.Session("chat-f")
	base := h.DeliverScript(harness.Delivery{Session: h.Session(""), HasModel: true})
	fork := h.DeliverScript(harness.Delivery{Session: chat, ForkFrom: "/data/workspace", ForkAt: "a1"})
	baseFork := h.DeliverScript(harness.Delivery{Session: h.Session(""), ForkFrom: "/data/workspace", ForkAt: "a1"})
	rewind := h.DeliverScript(harness.Delivery{Session: chat, RewindNonce: "n1", RewindAt: "a2"})
	spawn := "poseidon-ensure-session.sh chat-f"
	for _, c := range []struct {
		what, script, first, then string
	}{
		{"the base pane is revived with the wrapper", base, "", "'" + wrapperBin + "'"},
		{"a model reset compares against the default", base, "", `"${POSEIDON_MODEL:-claude-opus-5-5}"`},
		{"a fork is staged before its session spawns", fork, "printf '%s' '/data/workspace' > '/data/sessions/chat-f'/.poseidon-fork-from", spawn},
		{"a fork never overwrites the session's own transcripts", fork,
			`! ls "${CLAUDE_CONFIG_DIR:-/data/.claude}/projects/"'-data-sessions-chat-f'/*.jsonl`, spawn},
		{"a rewind records its cut point before the restart", rewind, spawn,
			"printf '%s' 'a2' > '/data/sessions/chat-f'/.poseidon-rewind-at\ntmux respawn-pane -k -t =chat-f:"},
		{"the plan dialog takes option 1", h.ApproveScript(chat), "", "tmux send-keys -t =chat-f: 1 2>/dev/null; sleep 0.4; tmux send-keys -t =chat-f: Enter"},
	} {
		then := strings.Index(c.script, c.then)
		if then < 0 || !strings.Contains(c.script[:then], c.first) {
			t.Errorf("%s: want %q, then %q:\n%s", c.what, c.first, c.then, c.script)
		}
	}
	if strings.Contains(baseFork, ".poseidon-fork-from") {
		t.Errorf("the base session is never a fork:\n%s", baseFork)
	}
	if bash, err := exec.LookPath("bash"); err == nil {
		for _, s := range []string{fork, rewind} {
			cmd := exec.Command(bash, "-n")
			cmd.Stdin = strings.NewReader(s)
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Errorf("bash syntax: %v\n%s", err, out)
			}
		}
	}
	env := h.(harness.PodEnver)
	if got := env.PodEnv("claude-opus-5-5"); got != nil {
		t.Errorf("an Anthropic model routes nowhere, got %v", got)
	}
	if got := env.PodEnv("openrouter/z-ai/glm-5"); !slices.Contains(got, harness.EnvVar{Name: "ANTHROPIC_BASE_URL", Value: "https://openrouter.ai/api"}) {
		t.Errorf("an OpenRouter model points Claude Code at OpenRouter, got %v", got)
	}
}

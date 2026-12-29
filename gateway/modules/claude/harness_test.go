package claude

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/RapidataAI/poseidon-core/gateway/modules/claude/settings"
	pkgharness "github.com/RapidataAI/poseidon-core/pkg/harness"
	"github.com/RapidataAI/poseidon-core/pkg/harness/harnesstest"
)

// Claude Code's descriptor, adapter and directory agree, and each of its hook events, as wired in both
// settings, hands poseidon-event the canonical event, Claude's own decision format coming back; its
// operator surface matches the golden.
func TestHarnessContract(t *testing.T) {
	harnesstest.Check(t, harness, "image/harnesses/claude")
	harnesstest.AssertGolden(t, harness.Adapter, "testdata/claude.golden.json")
	commands := func(file, event, matcher string) string {
		m, err := settings.Hooks(file == "dashboard")
		if err != nil {
			t.Fatal(err)
		}
		b, _ := json.Marshal(m)
		var hooks map[string][]struct {
			Matcher string
			Hooks   []struct{ Command string }
		}
		if err := json.Unmarshal(b, &hooks); err != nil {
			t.Fatal(err)
		}
		var cmds []string
		for _, g := range hooks[event] {
			for _, h := range g.Hooks {
				if g.Matcher == matcher && strings.Contains(h.Command, "poseidon-event") {
					cmds = append(cmds, h.Command)
				}
			}
		}
		if len(cmds) != 1 {
			t.Fatalf("%s %s %q: %d poseidon-event commands, want 1", file, event, matcher, len(cmds))
		}
		return cmds[0]
	}
	type data = pkgharness.EventData
	ms := func(n int64) *int64 { return &n }
	two := 2
	bash := map[string]any{"command": "ls"}
	var shims []harnesstest.Shim
	for _, file := range []string{"dashboard", "local"} {
		waits := map[string]string{"dashboard": "ExitPlanMode", "local": "AskUserQuestion|ExitPlanMode"}[file]
		shims = append(shims,
			harnesstest.Shim{Name: file + " SessionStart", Command: commands(file, "SessionStart", ""),
				Native: `{"cwd":"/w","model":"claude-x","source":"startup"}`,
				Want:   []harnesstest.Emitted{{Event: pkgharness.SessionStarted, Data: data{Cwd: "/w", Model: "claude-x"}}}},
			harnesstest.Shim{Name: file + " UserPromptSubmit", Command: commands(file, "UserPromptSubmit", ""),
				Native: `{"cwd":"/w","prompt":"hi","transcript_path":"/t"}`,
				Want:   []harnesstest.Emitted{{Event: pkgharness.TurnStarted, Data: data{Cwd: "/w", Prompt: "hi"}}}},
			harnesstest.Shim{Name: file + " PreToolUse, refused", Command: commands(file, "PreToolUse", ".*"),
				Native: `{"cwd":"/w","tool_name":"Bash","tool_input":{"command":"ls"},"tool_use_id":"t1"}`,
				Reply:  `{"decision":"deny","reason":"posted"}`,
				Stdout: `{"hookSpecificOutput":{"hookEventName":"PreToolUse","permissionDecision":"deny","permissionDecisionReason":"posted"}}`,
				Want:   []harnesstest.Emitted{{Event: pkgharness.ToolStarted, Data: data{Cwd: "/w", Name: "Bash", Input: bash, ID: "t1"}}}},
			harnesstest.Shim{Name: file + " PreToolUse, a plan", Command: commands(file, "PreToolUse", waits),
				Native: `{"cwd":"/w","tool_name":"ExitPlanMode","tool_input":{"plan":"P"}}`,
				Want:   []harnesstest.Emitted{{Event: pkgharness.TurnWaiting, Data: data{Cwd: "/w", Kind: "plan", Text: "P"}}}},
			harnesstest.Shim{Name: file + " PostToolUse", Command: commands(file, "PostToolUse", ".*"),
				Native: `{"cwd":"/w","tool_name":"Bash","tool_input":{"command":"ls"},"tool_response":{"stdout":"a"},"tool_use_id":"t1","duration_ms":4}`,
				Want: []harnesstest.Emitted{{Event: pkgharness.ToolFinished, Data: data{Cwd: "/w", Name: "Bash", Input: bash,
					Output: map[string]any{"stdout": "a"}, ID: "t1", DurationMs: ms(4)}}}},
			harnesstest.Shim{Name: file + " PostToolUse, answered", Command: commands(file, "PostToolUse", waits),
				Native: `{"cwd":"/w","tool_name":"ExitPlanMode"}`,
				Want:   []harnesstest.Emitted{{Event: pkgharness.TurnResumed, Data: data{Cwd: "/w"}}}},
			harnesstest.Shim{Name: file + " Stop", Command: commands(file, "Stop", ""),
				Native: `{"cwd":"/w","last_assistant_message":"done","background_tasks":[{},{}],"stop_hook_active":false}`,
				Want:   []harnesstest.Emitted{{Event: pkgharness.TurnEnded, Data: data{Cwd: "/w", Text: "done", BackgroundTasks: &two}}}},
			harnesstest.Shim{Name: file + " StopFailure", Command: commands(file, "StopFailure", ""),
				Native: `{"cwd":"/w","error":"rate_limit","error_details":"limit hit"}`,
				Want:   []harnesstest.Emitted{{Event: pkgharness.TurnFailed, Data: data{Cwd: "/w", Error: "rate_limit", Detail: "limit hit"}}}},
			harnesstest.Shim{Name: file + " StopFailure of a subagent", Command: commands(file, "StopFailure", ""),
				Native: `{"cwd":"/w","agent_id":"a1","error":"rate_limit","error_details":"limit hit"}`,
				Want:   []harnesstest.Emitted{{Event: pkgharness.SubagentEnded, Data: data{Cwd: "/w", Error: "rate_limit", Detail: "limit hit"}}}},
			harnesstest.Shim{Name: file + " SubagentStart", Command: commands(file, "SubagentStart", ""), Native: `{"cwd":"/w"}`,
				Want: []harnesstest.Emitted{{Event: pkgharness.SubagentStarted, Data: data{Cwd: "/w"}}}},
			harnesstest.Shim{Name: file + " SubagentStop", Command: commands(file, "SubagentStop", ""), Native: `{"cwd":"/w"}`,
				Want: []harnesstest.Emitted{{Event: pkgharness.SubagentEnded, Data: data{Cwd: "/w"}}}},
		)
	}
	shims = append(shims, harnesstest.Shim{Name: "a question waits where the dashboard does not take it",
		Command: commands("local", "PreToolUse", "AskUserQuestion|ExitPlanMode"),
		Native:  `{"cwd":"/w","tool_name":"AskUserQuestion","tool_input":{"questions":[{"question":"A?"},{"question":"B?"}]}}`,
		Want:    []harnesstest.Emitted{{Event: pkgharness.TurnWaiting, Data: data{Cwd: "/w", Kind: "question", Text: "A?\n\nB?"}}}})
	harnesstest.Shims(t, shims)
}

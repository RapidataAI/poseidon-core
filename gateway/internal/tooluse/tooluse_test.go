package tooluse

import (
	"slices"
	"strings"
	"testing"

	"github.com/RapidataAI/poseidon-core/gateway/internal/agents"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
)

// A module describes the tool names its harness's calls carry; these cover every input shape Summarize reads.
func init() {
	tools := map[string]string{
		"request_user_input": moduleapi.ToolSkip, "bash": moduleapi.ToolShell, "exec_command": moduleapi.ToolShell,
		"run_command": moduleapi.ToolShell, "read": moduleapi.ToolRead, "read_file": moduleapi.ToolRead,
		"view_file": moduleapi.ToolRead, "grep": moduleapi.ToolSearch, "grep_search": moduleapi.ToolSearch,
		"glob": moduleapi.ToolFind, "edit": moduleapi.ToolEdit, "edit_file": moduleapi.ToolEdit,
		"write": moduleapi.ToolWrite, "subagent": moduleapi.ToolDelegate, "subagent_spawn": moduleapi.ToolDelegate,
		"todowrite": moduleapi.ToolPlan, "update_plan": moduleapi.ToolPlan,
	}
	agents.Describe("fake", moduleapi.AgentIDs{Harnesses: []string{"fake"}}, []moduleapi.Harness{{ID: "fake", ToolKinds: tools}})
}

func TestSummarize(t *testing.T) {
	for name, tc := range map[string]struct {
		call Call
		want Step
	}{
		"a passing go test": {
			Call{Tool: "Bash", Input: map[string]any{"command": "go test ./checkout/..."}, Response: map[string]any{"stdout": "ok  \tcheckout\t0.2s\n"}},
			Step{Verb: "Run", Target: "go test ./checkout/...", Result: "tests passed", Outcome: OK},
		},
		"a command the agent described": {
			Call{Tool: "Bash", Input: map[string]any{"command": `psql -d identity -c "\d identity.users" 2>&1 | head -40`, "description": "Describe the identity\n users table"}},
			Step{Verb: "Run", Target: `psql -d identity -c "\d identity.users" 2>&1 | head -40`, Summary: "Describe the identity users table"},
		},
		"a lower-case command it described": {
			Call{Tool: "bash", Input: map[string]any{"command": "git status", "description": "Shows working tree status"}},
			Step{Verb: "Run", Target: "git status", Summary: "Shows working tree status"},
		},
		"a counted failure wins over passes": {
			Call{Tool: "Bash", Input: map[string]any{"command": "npx vitest run"}, Response: map[string]any{"stdout": "Tests  2 failed | 40 passed (42)", "exitCode": float64(1)}},
			Step{Verb: "Run", Target: "npx vitest run", Result: "2 failed", Outcome: Failed},
		},
		"dotnet counts": {
			Call{Tool: "Bash", Input: map[string]any{"command": "dotnet run --project X"}, Response: map[string]any{"stdout": "Passed!  - Failed: 0, Passed: 42, Skipped: 0"}},
			Step{Verb: "Run", Target: "dotnet run --project X", Result: "42 passed", Outcome: OK},
		},
		"a non-zero exit": {
			Call{Tool: "exec_command", Input: map[string]any{"cmd": "make build\nmore"}, Response: map[string]any{"exitCode": float64(2)}},
			Step{Verb: "Run", Target: "make build", Result: "exit 2", Outcome: Failed},
		},
		"opening a PR": {
			Call{Tool: "Bash", Input: map[string]any{"command": "poseidon-api /agent/pr/open -X POST"}, Response: map[string]any{"stdout": `{"url":"https://github.com/example-org/checkout/pull/412"}`}},
			Step{Verb: "Open", Target: "pull request", Result: "#412", Outcome: OK},
		},
		"opening a GitLab MR": {
			Call{Tool: "Bash", Input: map[string]any{"command": "poseidon-api /agent/pr/open -X POST"}, Response: map[string]any{"stdout": `{"url":"https://gitlab.example.com/group/sub/repo/-/merge_requests/99"}`}},
			Step{Verb: "Open", Target: "pull request", Result: "#99", Outcome: OK},
		},
		"opening a Forgejo PR": {
			Call{Tool: "Bash", Input: map[string]any{"command": "poseidon-api /agent/pr/open -X POST"}, Response: map[string]any{"stdout": `{"url":"https://git.example.com/org/repo/pulls/17"}`}},
			Step{Verb: "Open", Target: "pull request", Result: "#17", Outcome: OK},
		},
		"a clone": {
			Call{Tool: "Bash", Input: map[string]any{"command": `git clone --depth 1 https://github.com/example-org/example-api.git "$DATA_DIR/workspace/example-api"`}},
			Step{Verb: "Clone", Target: "example-api"},
		},
		"a read": {
			Call{Tool: "Read", Input: map[string]any{"file_path": "/data/workspace/checkout/config.go"}, Response: map[string]any{"numLines": float64(212)}},
			Step{Verb: "Read", Target: "checkout/config.go", Result: "212 lines"},
		},
		"a search": {
			Call{Tool: "Grep", Input: map[string]any{"pattern": "MaxBudget", "path": "/data/workspace/checkout"}, Response: map[string]any{"numFiles": float64(3)}},
			Step{Verb: "Search", Target: "MaxBudget in checkout", Result: "3 files"},
		},
		"an edit": {
			Call{Tool: "Edit", Input: map[string]any{"file_path": "/data/sessions/chat-1/checkout/config.go"}, Response: map[string]any{"additions": float64(3), "deletions": float64(1)}},
			Step{Verb: "Edit", Target: "checkout/config.go", Result: "+3 −1", Additions: 3, Deletions: 1},
		},
		"a new file": {
			Call{Tool: "Write", Input: map[string]any{"file_path": "/x/a_test.go", "writtenLines": float64(18)}},
			Step{Verb: "Write", Target: "/x/a_test.go", Result: "+18", Additions: 18},
		},
		"a subagent by description": {
			Call{Tool: "subagent", Input: map[string]any{"agent": "explore", "description": "List current directory files"}},
			Step{Verb: "Delegate", Target: "List current directory files"},
		},
		"an mcp call": {
			Call{Tool: "mcp__playwright__browser_click", Response: map[string]any{"isError": true}},
			Step{Verb: "Call", Target: "playwright · browser click", Outcome: Failed},
		},
		"a read by path": {
			Call{Tool: "read_file", Input: map[string]any{"path": "/data/workspace/checkout/calc.py"}},
			Step{Verb: "Read", Target: "checkout/calc.py"},
		},
		"an edit by find and replace": {
			Call{Tool: "edit_file", Input: map[string]any{"path": "calc.py", "find": "a", "replace": "b"}},
			Step{Verb: "Edit", Target: "calc.py"},
		},
		"a spawned subagent": {
			Call{Tool: "subagent_spawn", Input: map[string]any{"description": "Review the auth changes"}},
			Step{Verb: "Delegate", Target: "Review the auth changes"},
		},
		"a command with its summary": {
			Call{Tool: "run_command", Input: map[string]any{"CommandLine": "go test ./...", "toolSummary": "Run the tests"}},
			Step{Verb: "Run", Target: "go test ./...", Summary: "Run the tests"},
		},
		"a read by absolute path": {
			Call{Tool: "view_file", Input: map[string]any{"AbsolutePath": "/data/workspace/checkout/calc.py"}},
			Step{Verb: "Read", Target: "checkout/calc.py"},
		},
		"a search by query": {
			Call{Tool: "grep_search", Input: map[string]any{"Query": "MaxBudget", "SearchPath": "/data/workspace/checkout"}},
			Step{Verb: "Search", Target: "MaxBudget in checkout"},
		},
	} {
		got, ok := Summarize(tc.call)
		if !ok {
			t.Errorf("%s: skipped", name)
			continue
		}
		if got.Verb != tc.want.Verb || got.Target != tc.want.Target || got.Summary != tc.want.Summary || got.Result != tc.want.Result ||
			got.Outcome != tc.want.Outcome || got.Additions != tc.want.Additions || got.Deletions != tc.want.Deletions {
			t.Errorf("%s:\n got %+v\nwant %+v", name, got, tc.want)
		}
	}
}

func TestSummarizeReadsEitherHarnessPlan(t *testing.T) {
	todo, _ := Summarize(Call{Tool: "TodoWrite", Input: map[string]any{"todos": []any{
		map[string]any{"content": "Find the cap", "status": "completed"},
		map[string]any{"content": "Raise it", "status": "in_progress"},
		map[string]any{"content": "Open a PR", "status": "pending"},
	}}})
	steps, _ := Summarize(Call{Tool: "update_plan", Input: map[string]any{"plan": []any{
		map[string]any{"step": "Find the cap", "status": "completed"},
	}}})
	if todo.Verb != "Plan" || todo.Target != "3 steps" || todo.Result != "1 done" || len(todo.Plan) != 3 || todo.Plan[1].Status != "in_progress" {
		t.Fatalf("todo plan = %+v", todo)
	}
	if len(steps.Plan) != 1 || steps.Plan[0] != (PlanItem{Text: "Find the cap", Status: "completed"}) {
		t.Fatalf("steps plan = %+v", steps)
	}
}

func TestSummarizeSkipsQuestions(t *testing.T) {
	for _, tool := range []string{"request_user_input"} {
		if _, ok := Summarize(Call{Tool: tool}); ok {
			t.Errorf("%s is logged; the chat already shows it as a card", tool)
		}
	}
}

func TestClipKeepsTargetsShortAndOnOneLine(t *testing.T) {
	long := ""
	for range 50 {
		long += "word "
	}
	if got := clip(long); len([]rune(got)) != maxTarget || got[len(got)-len("…"):] != "…" {
		t.Fatalf("clip = %q", got)
	}
	if got := clip("a\n  b\tc"); got != "a b c" {
		t.Fatalf("clip = %q", got)
	}
}

func TestSummarizeKeepsTheWholeCallForAReaderWhoOpensIt(t *testing.T) {
	for name, tc := range map[string]struct {
		call Call
		want Detail
	}{
		"a command, verbatim, with both streams": {
			Call{Tool: "Bash", Input: map[string]any{"command": "cd checkout &&\n  go test ./...", "description": "Run tests"}, Response: map[string]any{"stdout": "ok  \tcheckout\t0.2s\n", "stderr": "warning: x\n"}},
			Detail{Input: "cd checkout &&\n  go test ./...", Output: "ok  \tcheckout\t0.2s\nwarning: x"},
		},
		"an edit's reported patch": {
			Call{Tool: "Edit", Input: map[string]any{"file_path": "/data/workspace/checkout/config.go", "old_string": "a", "new_string": "b"}, Response: map[string]any{"patch": []any{"@@ -1,1 +1,1 @@", "-a", "+b"}}},
			Detail{Input: "file_path: /data/workspace/checkout/config.go", Diff: []string{"@@ -1,1 +1,1 @@", "-a", "+b"}},
		},
		"an edit with no patch, from its strings": {
			Call{Tool: "edit", Input: map[string]any{"filePath": "a.go", "oldString": "x\ny", "newString": "z\n"}},
			Detail{Input: "filePath: a.go", Diff: []string{"-x", "-y", "+z"}},
		},
		"a new file": {
			Call{Tool: "Write", Input: map[string]any{"file_path": "a_test.go", "content": "package a\n\nfunc T() {}\n", "writtenLines": float64(4)}},
			Detail{Input: "file_path: a_test.go", Diff: []string{"+package a", "+", "+func T() {}"}},
		},
		"the files a search found": {
			Call{Tool: "Glob", Input: map[string]any{"pattern": "**/*.go"}, Response: map[string]any{"filenames": []any{"/data/workspace/checkout/a.go", "/data/workspace/checkout/b.go"}}},
			Detail{Input: "pattern: **/*.go", Output: "checkout/a.go\ncheckout/b.go"},
		},
		"an mcp call's arguments and answer": {
			Call{Tool: "mcp__example__search_messages", Input: map[string]any{"query": "budget", "limit": float64(5)}, Response: map[string]any{"text": "2 messages"}},
			Detail{Input: "limit: 5\nquery: budget", Output: "2 messages"},
		},
	} {
		got, _ := Summarize(tc.call)
		if got.Detail == nil {
			t.Errorf("%s: no detail", name)
			continue
		}
		if got.Detail.Input != tc.want.Input || got.Detail.Output != tc.want.Output || !slices.Equal(got.Detail.Diff, tc.want.Diff) {
			t.Errorf("%s:\n got %+v\nwant %+v", name, *got.Detail, tc.want)
		}
	}
}

func TestDetailIsCutAndAbsentWhenThereIsNothingMore(t *testing.T) {
	long := strings.Repeat("x", maxDetailText+50)
	got, _ := Summarize(Call{Tool: "Bash", Input: map[string]any{"command": "make"}, Response: map[string]any{"stdout": long + "END"}})
	if out := []rune(got.Detail.Output); len(out) != maxDetailText || !strings.HasSuffix(got.Detail.Output, "END") {
		t.Fatalf("a command's output keeps its tail: %d runes, ends %q", len(out), string(out[len(out)-5:]))
	}
	patch := make([]any, maxDiffLines+3)
	for i := range patch {
		patch[i] = "+line"
	}
	edit, _ := Summarize(Call{Tool: "Edit", Response: map[string]any{"patch": patch}})
	if n := len(edit.Detail.Diff); n != maxDiffLines+1 || edit.Detail.Diff[n-1] != "… 3 more lines" {
		t.Fatalf("diff = %d lines, last %q", n, edit.Detail.Diff[n-1])
	}
	if plan, _ := Summarize(Call{Tool: "TodoWrite", Input: map[string]any{"todos": []any{}}}); plan.Detail != nil {
		t.Fatalf("a plan shows its items, not a detail: %+v", plan.Detail)
	}
	if bare, _ := Summarize(Call{Tool: "mcp__x__y"}); bare.Detail != nil {
		t.Fatalf("a call with nothing in or out has no detail: %+v", bare.Detail)
	}
}

func TestSummarizeKeepsHowLongTheCallRan(t *testing.T) {
	for name, tc := range map[string]struct {
		ms   int64
		want int
	}{
		"timed":           {3214, 3214},
		"untimed":         {0, 0},
		"a negative skew": {-5, 0},
		"a clock jump":    {maxDuration + 1, 0},
	} {
		if got, _ := Summarize(Call{Tool: "Bash", Input: map[string]any{"command": "make"}, DurationMs: tc.ms}); got.DurationMs != tc.want {
			t.Errorf("%s: DurationMs = %d, want %d", name, got.DurationMs, tc.want)
		}
	}
}

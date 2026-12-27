package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/RapidataAI/poseidon-core/pkg/harness"
)

func TestCommandDecision(t *testing.T) {
	cli := []harness.Manifest{{ProcessName: "agentcli", InferenceEnv: []string{"AGENT_BASE_URL", "AGENT_API_KEY"}}}
	for _, tc := range []struct {
		cmd, want string // want: a word the deny reason holds, "" for allowed
	}{
		{"git rebase --continue && git push -f origin HEAD", "rebase"},
		{"GIT_EDITOR=true git rebase --continue", ""},
		{"git push origin feat/x", ""},
		{"AGENT_BASE_URL=http://proxy agentcli -p hi", "AGENT_BASE_URL"},
		{"export AGENT_API_KEY=$KEY; /usr/local/bin/agentcli -p hi", "AGENT_API_KEY"},
		{"AGENT_API_KEY=$KEY python gen.py", ""},
		{"agentcli -p 'say AGENT_BASE_URL=x'", ""},
	} {
		t.Run(tc.cmd, func(t *testing.T) {
			d, ok := commandDecision(tc.cmd, cli)
			if ok != (tc.want != "") || ok && (d.Decision != "deny" || !strings.Contains(d.Reason, tc.want)) {
				t.Errorf("commandDecision = %+v, %v; want deny naming %q", d, ok, tc.want)
			}
		})
	}
}

// The loader names a repo's agent doc the first time a command reaches the repo, once per session, and
// never a repo whose doc the harness already reported loading.
func TestRepoDocContext(t *testing.T) {
	data := t.TempDir()
	t.Setenv("DATA_DIR", data)
	ws := filepath.Join(data, "workspace")
	for _, repo := range []string{"docd", "plain", "loaded"} {
		if err := os.MkdirAll(filepath.Join(ws, repo, ".git"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	put(t, filepath.Join(ws, "docd", "AGENTS.md"), "# docd\n"+strings.Repeat("line\n", repoDocScreenLines+5))
	t.Setenv("POSEIDON_HARNESS_ROOTS", filepath.Join(data, "harnesses"))
	put(t, filepath.Join(data, "harnesses", "cli", "harness.json"), `{"contextFiles":["CLI.md"]}`)
	put(t, filepath.Join(ws, "loaded", "CLI.md"), "# loaded\n")
	runDocLoadedCmd(strings.NewReader(`{"path":"` + filepath.Join(ws, "loaded", "CLI.md") + `","session":"s1"}`))

	for _, tc := range []struct {
		name, cmd, cwd, session, want string // want: "" for no context
	}{
		{"cd into a repo", "cd docd && go test ./...", ws, "s1", "docd/AGENTS.md"},
		{"the same repo again", "cd docd && go vet ./...", ws, "s1", ""},
		{"a new session hears it again", "ls -la " + filepath.Join(ws, "docd"), ws, "s2", "docd/AGENTS.md"},
		{"the cwd is the repo", "make test", filepath.Join(ws, "docd"), "s3", "docd/AGENTS.md"},
		{"a repo with no doc", "cd plain && make", ws, "s1", ""},
		{"a doc the harness loaded", "git -C loaded status", ws, "s1", ""},
		{"outside any repo", "ls", ws, "s1", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := repoDocContext(tc.cmd, tc.cwd, tc.session)
			if tc.want == "" && got != "" || !strings.Contains(got, tc.want) {
				t.Fatalf("context = %q, want it to name %q", got, tc.want)
			}
			if tc.want != "" && !strings.Contains(got, "[… the rest") {
				t.Errorf("a long doc is cut to its first screen: %q", got)
			}
		})
	}
}

// A harness hears a repo's doc on the event its CLI can add context to: tool.started, or tool.finished.
func TestRepoDocsOn(t *testing.T) {
	data := t.TempDir()
	t.Setenv("DATA_DIR", data)
	t.Setenv("POSEIDON_HARNESS_ROOTS", filepath.Join(data, "harnesses"))
	t.Setenv("POSEIDON_HARNESSES_DIR", filepath.Join(data, "none"))
	t.Setenv("POSEIDON_GATEWAY_URL", "")
	put(t, filepath.Join(data, "harnesses", "pre", "harness.json"), `{}`)
	put(t, filepath.Join(data, "harnesses", "post", "harness.json"), `{"repoDocsOn":"tool.finished"}`)
	put(t, filepath.Join(data, "workspace", "r", ".git", "HEAD"), "ref: refs/heads/main\n")
	put(t, filepath.Join(data, "workspace", "r", "AGENTS.md"), "# r\n")
	put(t, lessonsFile(), `[{"id":1,"target":"org","body":"b","trigger":"make"}]`)
	for _, tc := range []struct {
		harness, event, session string
		want                    bool
	}{
		{"pre", "tool.started", "a", true},
		{"pre", "tool.finished", "b", false},
		{"post", "tool.started", "c", false},
		{"post", "tool.finished", "d", true},
	} {
		t.Run(tc.harness+" "+tc.event, func(t *testing.T) {
			t.Setenv("POSEIDON_HARNESS", tc.harness)
			var out strings.Builder
			in := `{"name":"exec","session_id":"` + tc.session + `","cwd":"` + filepath.Join(data, "workspace") +
				`","input":{"workdir":"r","command":["bash","-lc","make"]}}`
			runEventCmd([]string{tc.event}, strings.NewReader(in), &out)
			for _, part := range []string{"AGENTS.md", "Lesson 1-0"} {
				if got := strings.Contains(out.String(), part); got != tc.want {
					t.Errorf("stdout = %q, want %s in it %v", out.String(), part, tc.want)
				}
			}
		})
	}
}

package operator

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

type fakeProc struct {
	pid, ppid int
	comm      string
}

// runPaneHook runs poseidon-pane-register-hook.sh against a fake /proc whose
// process tree is procs, starting the ancestry walk at hookParent.
func runPaneHook(t *testing.T, procs []fakeProc, hookParent int, env ...string) (string, bool) {
	t.Helper()
	dir := t.TempDir()
	proc := filepath.Join(dir, "proc")
	for _, p := range procs {
		d := filepath.Join(proc, fmt.Sprint(p.pid))
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
		stat := fmt.Sprintf("%d (%s) S %d 1 1 0 -1\n", p.pid, p.comm, p.ppid)
		_ = os.WriteFile(filepath.Join(d, "stat"), []byte(stat), 0o644)
		_ = os.WriteFile(filepath.Join(d, "comm"), []byte(p.comm+"\n"), 0o644)
	}
	transcript := filepath.Join(dir, "t.jsonl")
	_ = os.WriteFile(transcript, []byte("{}\n{}\n"), 0o644)

	cmd := exec.Command("bash", "../image/libexec/poseidon-pane-register-hook.sh")
	cmd.Env = append(os.Environ(),
		"DATA_DIR="+dir,
		"POSEIDON_PROC_DIR="+proc,
		fmt.Sprintf("POSEIDON_HOOK_PPID=%d", hookParent))
	cmd.Env = append(cmd.Env, env...)
	cmd.Stdin = strings.NewReader(`{"hook_event_name":"SessionStart","source":"startup","transcript_path":"` + transcript + `"}`)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("hook failed: %v\n%s", err, out)
	}
	entries, _ := filepath.Glob(filepath.Join(dir, ".poseidon-chat-stream.d", "panes", "*"))
	if len(entries) == 0 {
		return "", false
	}
	b, _ := os.ReadFile(entries[0])
	return strings.TrimRight(string(b), "\n"), true
}

func TestPaneRegisterHook(t *testing.T) {
	if _, err := exec.LookPath("jq"); err != nil {
		t.Skip("jq not installed")
	}
	const wrapper = 100
	pane := []fakeProc{{wrapper, 1, "bash"}, {200, wrapper, "claude"}, {201, 200, "sh"}}
	// A `claude -p` the pane's claude ran from its Bash tool, under a shell.
	nested := append(append([]fakeProc{}, pane...),
		fakeProc{300, 200, "bash"}, fakeProc{301, 300, "claude"}, fakeProc{302, 301, "sh"})
	// Same, with the Bash tool's shell exec'ing straight into the nested claude.
	execd := append(append([]fakeProc{}, pane...), fakeProc{400, 200, "claude"})

	cases := []struct {
		name   string
		procs  []fakeProc
		parent int
		env    []string
		want   bool
	}{
		{"pane claude, hook under sh", pane, 201, []string{"POSEIDON_PANE_PID=100", "POSEIDON_SESSION_KEY=chat.1:2"}, true},
		{"pane claude, hook direct", pane, 200, []string{"POSEIDON_PANE_PID=100"}, true},
		{"no marker", pane, 201, nil, false},
		{"nested claude -p", nested, 302, []string{"POSEIDON_PANE_PID=100"}, false},
		{"nested claude exec'd", execd, 400, []string{"POSEIDON_PANE_PID=100"}, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, ok := runPaneHook(t, c.procs, c.parent, append([]string{"POSEIDON_PANE_PID=", "POSEIDON_SESSION_KEY="}, c.env...)...)
			if ok != c.want {
				t.Fatalf("registered=%v want %v (entry %q)", ok, c.want, got)
			}
			if ok {
				f := strings.Split(got, "\t")
				if len(f) != 3 || !strings.HasSuffix(f[0], "/t.jsonl") || f[1] != "2" {
					t.Fatalf("entry %q", got)
				}
				if c.name == "pane claude, hook under sh" && f[2] != "chat.1:2" {
					t.Fatalf("key %q", f[2])
				}
			}
		})
	}
}

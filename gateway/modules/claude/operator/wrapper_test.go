package operator

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/RapidataAI/poseidon-core/pkg/harness"
)

// A fork or a retry resumes the agent's conversation only through the message it was cut at, as the
// chat shows it; one whose message the transcript lacks starts empty and says so in the chat.
func TestWrapperCutsTheResumedConversation(t *testing.T) {
	if _, err := exec.LookPath("jq"); err != nil {
		t.Skip("jq not installed")
	}
	wrapper, err := filepath.Abs("../image/libexec/poseidon-cli-claude.sh")
	if err != nil {
		t.Fatal(err)
	}
	slug := func(p string) string {
		return strings.Map(func(r rune) rune {
			if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' {
				return r
			}
			return '-'
		}, p)
	}
	for _, c := range []struct {
		name, mark, at string
		fork           bool
		want           []string // the resumed transcript's records; nil = no resume
	}{
		{"fork at the first reply", ".poseidon-fork-at", "a1", true, []string{"u1", "a1"}},
		{"fork at a missing record", ".poseidon-fork-at", "gone", true, nil},
		{"retry at the first reply", ".poseidon-rewind-at", "a1", false, []string{"u1", "a1"}},
		{"retry at a missing record", ".poseidon-rewind-at", "gone", false, nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			root := t.TempDir()
			bin, cfg := filepath.Join(root, "bin"), filepath.Join(root, "cfg")
			src := filepath.Join(root, "workspace")
			wd := src
			if c.fork {
				wd = filepath.Join(root, "sessions", "chat-f")
			}
			srcDir := filepath.Join(cfg, "projects", slug(src))
			for _, d := range []string{bin, srcDir, wd} {
				if err := os.MkdirAll(d, 0o755); err != nil {
					t.Fatal(err)
				}
			}
			write := func(p, s string, mode os.FileMode) {
				if err := os.WriteFile(p, []byte(s), mode); err != nil {
					t.Fatal(err)
				}
			}
			var transcript strings.Builder
			for _, id := range []string{"u1", "a1", "u2", "a2"} {
				transcript.WriteString(`{"type":"user","uuid":"` + id + `","sessionId":"src"}` + "\n")
			}
			write(filepath.Join(srcDir, "src.jsonl"), transcript.String(), 0o644)
			write(filepath.Join(bin, "claude"), "#!/bin/sh\nprintf '%s\\n' \"$@\" > "+filepath.Join(root, "args")+
				"\nprintf '%s' \"${CLAUDE_CODE_RESUME_SOURCE_ALIVE-unset}\" > "+filepath.Join(root, "alive")+"\n", 0o755)
			write(filepath.Join(bin, "poseidon-api"), "#!/bin/sh\ncat > "+filepath.Join(root, "note")+"\n", 0o755)
			write(filepath.Join(bin, "poseidon-launch-mark"), "#!/bin/sh\necho mark\n", 0o755)
			write(filepath.Join(bin, "poseidon-env.sh"), "", 0o644)
			if c.fork {
				write(filepath.Join(wd, ".poseidon-fork-from"), src, 0o644)
			}
			write(filepath.Join(wd, c.mark), c.at, 0o644)

			cmd := exec.Command("bash", "-c", `PATH="$POSEIDON_BIN:$PATH" exec bash "$0" "$1"`, wrapper, wd)
			cmd.Env = append(os.Environ(), "HOME="+root, "DATA_DIR="+root, "CLAUDE_CONFIG_DIR="+cfg, "POSEIDON_BIN="+bin,
				"POSEIDON_SESSION_KEY=chat-f", "POSEIDON_RUNTIME_DIR="+root)
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("wrapper: %v\n%s", err, out)
			}
			args, _ := os.ReadFile(filepath.Join(root, "args"))
			argv := strings.Split(strings.TrimSpace(string(args)), "\n")
			if slices.Contains(argv, "--resume-session-at") {
				t.Errorf("launched with --resume-session-at, which the interactive REPL ignores: %q", argv)
			}
			i := slices.Index(argv, "--resume")
			if c.want == nil {
				note, _ := os.ReadFile(filepath.Join(root, "note"))
				if i >= 0 || slices.Contains(argv, "--continue") || !strings.Contains(string(note), "no memory of this chat") {
					t.Errorf("launched %q and posted %q; want a fresh conversation and a note in the chat", argv, note)
				}
				return
			}
			if i < 0 || i+1 >= len(argv) || !slices.Contains(argv, "--fork-session") {
				t.Fatalf("launched %q; want --resume <cut> --fork-session", argv)
			}
			resumed, err := os.ReadFile(filepath.Join(cfg, "projects", slug(wd), argv[i+1]+".jsonl"))
			if err != nil {
				t.Fatalf("resumed transcript: %v", err)
			}
			var got []string
			for line := range strings.SplitSeq(strings.TrimSpace(string(resumed)), "\n") {
				var rec struct{ UUID string }
				_ = json.Unmarshal([]byte(line), &rec)
				got = append(got, rec.UUID)
			}
			if !slices.Equal(got, c.want) {
				t.Errorf("resumed records %v, want %v", got, c.want)
			}
			// A fork's source chat is still running, so the fork must not restore its background tasks;
			// a retry replaces its own pane and restores them.
			alive, _ := os.ReadFile(filepath.Join(root, "alive"))
			if stamped := regexp.MustCompile(`^\d{4}-\d{2}-\d{2}T`).Match(alive); stamped != c.fork {
				t.Errorf("CLAUDE_CODE_RESUME_SOURCE_ALIVE = %q; want a boundary timestamp only for a fork", alive)
			}
		})
	}
}

// A fork's annotation outlives its disk, so the first delivery to a restored disk stages the fork
// again. A session that holds its own conversation keeps it instead of being cut back to the fork point.
func TestAForkNeverReplacesTheSessionsOwnConversation(t *testing.T) {
	if _, err := exec.LookPath("jq"); err != nil {
		t.Skip("jq not installed")
	}
	wrapper, err := filepath.Abs("../image/libexec/poseidon-cli-claude.sh")
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		name string
		own  bool
	}{{"a new fork is cut at its message", false}, {"a restored fork resumes its own conversation", true}} {
		t.Run(c.name, func(t *testing.T) {
			root := t.TempDir()
			bin, cfg := filepath.Join(root, "bin"), filepath.Join(root, "cfg")
			src, wd := filepath.Join(root, "workspace"), filepath.Join(root, "sessions", "chat-f")
			write := func(p, s string, mode os.FileMode) {
				t.Helper()
				if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(p, []byte(s), mode); err != nil {
					t.Fatal(err)
				}
			}
			records := func(ids ...string) string {
				var b strings.Builder
				for _, id := range ids {
					b.WriteString(`{"type":"user","uuid":"` + id + `","sessionId":"src"}` + "\n")
				}
				return b.String()
			}
			write(filepath.Join(cfg, "projects", projectSlug(src), "src.jsonl"), records("u1", "a1", "u2", "a2"), 0o644)
			if c.own {
				write(filepath.Join(cfg, "projects", projectSlug(wd), "own.jsonl"), records("u1", "a1", "u9", "a9"), 0o644)
			}
			write(filepath.Join(bin, "claude"), "#!/bin/sh\nprintf '%s\\n' \"$@\" > "+filepath.Join(root, "args")+"\n", 0o755)
			write(filepath.Join(bin, "poseidon-api"), "#!/bin/sh\ncat > /dev/null\n", 0o755)
			write(filepath.Join(bin, "poseidon-launch-mark"), "#!/bin/sh\necho mark\n", 0o755)
			write(filepath.Join(bin, "poseidon-env.sh"), "", 0o644)
			env := append(os.Environ(), "HOME="+root, "DATA_DIR="+root, "CLAUDE_CONFIG_DIR="+cfg, "POSEIDON_BIN="+bin,
				"POSEIDON_SESSION_KEY=chat-f", "POSEIDON_RUNTIME_DIR="+root)

			mark := exec.Command("bash", "-c", "set -e\n"+forkMarkScript(harness.Delivery{Session: harness.Session{Workdir: wd}, ForkFrom: src, ForkAt: "a1"}))
			mark.Env = env
			if out, err := mark.CombinedOutput(); err != nil {
				t.Fatalf("fork mark: %v\n%s", err, out)
			}
			launch := exec.Command("bash", "-c", `PATH="$POSEIDON_BIN:$PATH" exec bash "$0" "$1"`, wrapper, wd)
			launch.Env = env
			if out, err := launch.CombinedOutput(); err != nil {
				t.Fatalf("wrapper: %v\n%s", err, out)
			}
			args, _ := os.ReadFile(filepath.Join(root, "args"))
			argv := strings.Split(strings.TrimSpace(string(args)), "\n")
			if forked := slices.Contains(argv, "--fork-session"); forked == c.own {
				t.Errorf("launched %q: forked = %v, want %v", argv, forked, !c.own)
			}
		})
	}
}

// A resumed claude that was killed leaves its conversation for the next launch; only a --continue that found none
// starts a fresh one.
func TestAKilledClaudeKeepsItsConversation(t *testing.T) {
	wrapper, err := filepath.Abs("../image/libexec/poseidon-cli-claude.sh")
	if err != nil {
		t.Fatal(err)
	}
	const session = `d="$DATA_DIR/.poseidon-chat-stream.d/panes"; mkdir -p "$d"
echo new > "$d/tmp"; mv "$d/tmp" "$d/$(printf %s "$POSEIDON_SESSION_KEY" | md5sum | cut -d' ' -f1)"; `
	for _, c := range []struct {
		name, claude string
		want         int // launches
	}{
		{"killed after it resumed", session + "exit 137", 1},
		{"killed while loading", "exit 137", 1},
		{"failed after it resumed", session + "exit 1", 1},
		{"nothing to continue", "exit 1", 2},
	} {
		t.Run(c.name, func(t *testing.T) {
			root := t.TempDir()
			for name, body := range map[string]string{
				"claude":               "#!/bin/bash\necho \"$*\" >> \"$DATA_DIR/launches\"\n" + c.claude + "\n",
				"poseidon-launch-mark": "#!/bin/sh\n",
				"poseidon-env.sh":      "",
			} {
				if err := os.WriteFile(filepath.Join(root, name), []byte(body), 0o755); err != nil {
					t.Fatal(err)
				}
			}
			if err := os.WriteFile(filepath.Join(root, ".poseidon-cli-initialized"), nil, 0o644); err != nil {
				t.Fatal(err)
			}
			// A woken pane has the entry its last life left.
			if out, err := exec.Command("env", "DATA_DIR="+root, "POSEIDON_SESSION_KEY=chat-1", "bash", "-c", session).CombinedOutput(); err != nil {
				t.Fatalf("seed: %v\n%s", err, out)
			}
			cmd := exec.Command("bash", "-c", `PATH="$POSEIDON_BIN:$PATH" exec bash "$0" "$1"`, wrapper, root)
			cmd.Env = append(os.Environ(), "HOME="+root, "DATA_DIR="+root, "POSEIDON_BIN="+root, "POSEIDON_SESSION_KEY=chat-1",
				"POSEIDON_RUNTIME_DIR="+root)
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("wrapper: %v\n%s", err, out)
			}
			raw, _ := os.ReadFile(filepath.Join(root, "launches"))
			got := strings.Split(strings.TrimSpace(string(raw)), "\n")
			if len(got) != c.want || !strings.Contains(got[0], "--continue") || len(got) == 2 && strings.Contains(got[1], "--continue") {
				t.Errorf("launched %q, want %d, only the first with --continue", got, c.want)
			}
		})
	}
}

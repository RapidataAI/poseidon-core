package harness

import (
	"crypto/md5"
	"encoding/hex"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// A pane whose secrets or .mcp.json moved is restarted by the delivery that reaches it idle, and
// never mid-turn or when nothing changed.
func TestLaunchRespawnScript(t *testing.T) {
	root := t.TempDir()
	launchedDir, stoppedDir, submitsDir = filepath.Join(root, "l"), filepath.Join(root, "st"), filepath.Join(root, "su")
	t.Cleanup(func() {
		launchedDir, stoppedDir, submitsDir = LaunchedDir, StoppedDir, SubmitsDir
	})
	bin := filepath.Join(root, "bin")
	calls := filepath.Join(root, "tmux.log")
	for _, d := range []string{launchedDir, stoppedDir, submitsDir, bin} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	write := func(p, s string) {
		if err := os.WriteFile(p, []byte(s), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	write(filepath.Join(bin, "tmux"), "#!/bin/sh\necho \"$@\" >> "+calls+"\n")
	write(filepath.Join(bin, "poseidon-launch-mark"), "#!/bin/sh\necho current\n")
	s := Session{Name: "agent", Workdir: "/data/workspace", Base: true}
	sum := md5.Sum([]byte(s.Workdir))
	h := hex.EncodeToString(sum[:])

	run := func(launched, stopped, submitted string) bool {
		t.Helper()
		_ = os.Remove(calls)
		write(filepath.Join(launchedDir, h), launched+"\n")
		write(filepath.Join(stoppedDir, h), stopped)
		write(filepath.Join(submitsDir, h), submitted)
		cmd := exec.Command("bash", "-c", "set -e\nPATH=\"$STUB_BIN:$PATH\"\n"+launchRespawnScript(s, wrapperLaunch(testWrapperBin, s), true))
		cmd.Env = append(os.Environ(), "STUB_BIN="+bin)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("script failed: %v\n%s", err, out)
		}
		b, _ := os.ReadFile(calls)
		return strings.Contains(string(b), "respawn-pane -k -t =agent:")
	}
	if !run("old", "200", "100") {
		t.Error("stale mark, idle (Stop after the last submit): want a respawn")
	}
	if run("old", "100", "200") {
		t.Error("stale mark mid-turn (a submit after the last Stop): must not respawn")
	}
	if run("current", "200", "100") {
		t.Error("mark current: must not respawn")
	}
}

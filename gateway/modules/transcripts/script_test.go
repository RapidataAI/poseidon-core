package transcripts

import (
	"crypto/md5" //nolint:gosec // the pane registry's file name, as the vessel names it
	"encoding/hex"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi/moduletest"
)

// The vessel's side of a lost disk, run by vessel/poseidon-transcripts.sh against this handler: every
// chat's transcript and rewind receipt is back where it was, the opening prompt does not run again,
// and the pane registry stays behind, so the chat stream does not relay old turns a second time.
func TestScriptRestoresALostDiskInPlace(t *testing.T) {
	for _, tool := range []string{"bash", "curl", "tar", "flock", "md5sum"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skip(tool + " not installed")
		}
	}
	if _, err := os.Stat("/tmp/poseidon-transcripts-off"); err == nil {
		t.Skip("a gateway without a bucket switched snapshots off on this machine")
	}
	script, err := filepath.Abs("../../../vessel/poseidon-transcripts.sh")
	if err != nil {
		t.Fatal(err)
	}
	store := newFakeStore()
	srv := httptest.NewServer(newHost(t, store).Handler(vesselViewer("session-a")))
	defer srv.Close()

	root := t.TempDir()
	write := func(p, s string, mode os.FileMode) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(s), mode); err != nil {
			t.Fatal(err)
		}
	}
	bin := filepath.Join(root, "bin")
	// The claude module's directory beside another harness's, under one root.
	harnesses := filepath.Join(root, "harnesses")
	claudeDir, err := filepath.Abs("../claude/image/harnesses/claude")
	if err != nil {
		t.Fatal(err)
	}
	write(filepath.Join(harnesses, "relay", "harness.json"), `{"transcriptStores": [".relay/sessions"]}`, 0o644)
	if err := os.Symlink(claudeDir, filepath.Join(harnesses, "claude")); err != nil {
		t.Fatal(err)
	}
	write(filepath.Join(bin, "poseidon-api"), "#!/bin/sh\np=$1\nshift\nexec curl -sS \"$POSEIDON_GATEWAY_URL$p\" \"$@\"\n", 0o755)
	// The script reads harness.json through poseidon-init harness-field, as the platform image ships it.
	if out, err := exec.Command("go", "build", "-o", filepath.Join(bin, "poseidon-init"),
		"github.com/RapidataAI/poseidon-core/cmd/poseidon-init").CombinedOutput(); err != nil {
		t.Fatalf("building poseidon-init: %v\n%s", err, out)
	}
	run := func(dataDir, mode, url string) {
		t.Helper()
		cmd := exec.Command("bash", script, mode)
		cmd.Env = append(os.Environ(), "DATA_DIR="+dataDir, "POSEIDON_BIN="+bin, "POSEIDON_GATEWAY_URL="+url,
			"POSEIDON_AUTH_TOKEN=token", "POSEIDON_VESSEL_NAME=session-a", "POSEIDON_HARNESS=claude",
			"POSEIDON_HARNESSES_DIR="+harnesses,
			"CLAUDE_CONFIG_DIR=", "POSEIDON_RESTORE_RETRY_S=0")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%s: %v\n%s", mode, err, out)
		}
	}

	pane := md5.Sum([]byte("chat-1")) //nolint:gosec // see the import
	lost := map[string]string{
		".claude/projects/-data-workspace/base.jsonl":     "the vessel's own chat\n",
		".claude/projects/-data-sessions-chat-1/c1.jsonl": "a fork, days past its fork point\n",
		".claude/projects/-data-sessions-cht-2/c2.jsonl":  "another chat\n",
		"sessions/chat-1/.poseidon-rewind-done":           "a1b2c3",
		".relay/sessions/2026/11/19/rollout-a.jsonl":      "a relay thread on the same vessel\n",
		".poseidon-chat-stream.d/panes/" + hex.EncodeToString(pane[:]): "/data/.claude/projects/" +
			"-data-sessions-chat-1/c1.jsonl\t1\tchat-1\n",
	}
	old := filepath.Join(root, "old")
	for name, body := range lost {
		write(filepath.Join(old, name), body, 0o644)
	}
	run(old, "snapshot-now", srv.URL)
	if _, ok := store.objs[snapshotKey("session-a")]; !ok {
		t.Fatal("the snapshot never reached the gateway")
	}
	// A vessel moved to another cluster may carry a mark naming itself; its own snapshot still wins.
	if _, err := store.Put(t.Context(), restoreKey("session-a"),
		strings.NewReader(`{"sourceVessel":"session-a","sessionKey":""}`), nil); err != nil {
		t.Fatal(err)
	}

	disk := filepath.Join(root, "new")
	write(filepath.Join(disk, ".poseidon-initial-prompt"), "the opening prompt, answered days ago", 0o644)
	write(filepath.Join(disk, ".claude/projects/-data-workspace/base.jsonl"), "written on this disk\n", 0o644)
	run(disk, "restore", srv.URL)

	for name, body := range lost {
		got, err := os.ReadFile(filepath.Join(disk, name))
		switch {
		case strings.HasPrefix(name, ".poseidon-chat-stream.d/"):
			if err == nil {
				t.Errorf("restored the pane registry entry %s", name)
			}
		case strings.HasSuffix(name, "base.jsonl"):
			if string(got) != "written on this disk\n" {
				t.Errorf("%s = %q: the restore overwrote a file the new disk wrote", name, got)
			}
		case string(got) != body:
			t.Errorf("%s = %q (%v), want %q", name, got, err, body)
		}
	}
	for name, want := range map[string]bool{
		".poseidon-cli-initialized": true, ".poseidon-prompt-seeded": true, ".poseidon-initial-prompt": false,
		"workspace/.poseidon-fork-from": false,
	} {
		if _, err := os.Stat(filepath.Join(disk, name)); (err == nil) != want {
			t.Errorf("%s exists = %v, want %v", name, err == nil, want)
		}
	}

	// A chat salvaged from its recorded messages starts its agent on them.
	authors := &moduletest.Authors{
		Chats:   map[string]moduleapi.ChatInfo{"lost": {ID: "lost", Vessel: "ves-lost", Title: "Contract"}},
		IDs:     map[moduletest.ChatOf]string{{Vessel: "ves-lost", SessionKey: ""}: "lost"},
		History: map[moduletest.ChatOf][]moduleapi.ChatTurn{{Vessel: "ves-lost", SessionKey: ""}: {{Seq: 1, Role: "user", Text: "draft it"}}},
	}
	if _, err := store.Put(t.Context(), restoreKey("session-a"),
		strings.NewReader(`{"sourceVessel":"ves-lost","chatId":"lost","messages":true}`), nil); err != nil {
		t.Fatal(err)
	}
	delete(store.objs, snapshotKey("session-a"))
	salvaged := httptest.NewServer(newHost(t, store, moduletest.WithChatAuthors(authors)).Handler(vesselViewer("session-a")))
	defer salvaged.Close()
	fresh := filepath.Join(root, "fresh")
	write(filepath.Join(fresh, ".keep"), "", 0o644)
	run(fresh, "restore", salvaged.URL)
	if got, err := os.ReadFile(filepath.Join(fresh, ".poseidon-initial-prompt")); err != nil ||
		!strings.HasPrefix(string(got), salvageOpening) || !strings.Contains(string(got), "draft it") {
		t.Errorf("salvage prompt = %q, %v", got, err)
	}

	// Its own snapshot does not unpack: no half conversation stays, and its messages replace the opening prompt.
	broken := snapshotOf(t, map[string]string{".claude/projects/-data-workspace/a.jsonl": strings.Repeat("a turn\n", 1000)})
	if _, err := store.Put(t.Context(), snapshotKey("session-a"), strings.NewReader(broken[:len(broken)-20]), nil); err != nil {
		t.Fatal(err)
	}
	authors.Chats["own"] = moduleapi.ChatInfo{ID: "own", Vessel: "session-a"}
	authors.IDs[moduletest.ChatOf{Vessel: "session-a"}] = "own"
	authors.History[moduletest.ChatOf{Vessel: "session-a"}] = []moduleapi.ChatTurn{{Seq: 1, Role: "user", Text: "fix the roof"}}
	half := filepath.Join(root, "half")
	write(filepath.Join(half, ".poseidon-initial-prompt"), "the opening prompt, answered days ago", 0o644)
	run(half, "restore", salvaged.URL)
	if got, err := os.ReadFile(filepath.Join(half, ".poseidon-initial-prompt")); err != nil || !strings.Contains(string(got), "fix the roof") {
		t.Errorf("prompt after a broken snapshot = %q, %v", got, err)
	}
	for name, want := range map[string]bool{".poseidon-prompt-seeded": true, ".poseidon-cli-initialized": false,
		".claude/projects/-data-workspace/a.jsonl": false} {
		if _, err := os.Stat(filepath.Join(half, name)); (err == nil) != want {
			t.Errorf("after a broken snapshot %s exists = %v, want %v", name, err == nil, want)
		}
	}
}

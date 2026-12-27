package harness

import (
	"crypto/md5"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"unicode"
)

// The empty routing key must resolve to the base "agent" session and workdir.
// tmux parses '.' and ':' as window and pane selectors, so a routing key
// carrying either would address the wrong pane.
func TestPaneSession(t *testing.T) {
	cases := map[string]Session{
		"": {Key: "", Name: "agent", Workdir: "/data/workspace", Base: true},
		// A routing key that sanitizes to the base pane's name IS the base pane.
		"agent":        {Key: "agent", Name: "agent", Workdir: "/data/workspace", Base: true},
		"chat-abc123":  {Key: "chat-abc123", Name: "chat-abc123", Workdir: "/data/sessions/chat-abc123"},
		"a.b":          {Key: "a.b", Name: "a-b", Workdir: "/data/sessions/a-b"},
		"a:b":          {Key: "a:b", Name: "a-b", Workdir: "/data/sessions/a-b"},
		"chat.1:2":     {Key: "chat.1:2", Name: "chat-1-2", Workdir: "/data/sessions/chat-1-2"},
		"../a;id $(x)": {Key: "../a;id $(x)", Name: "aidx", Workdir: "/data/sessions/aidx"},
		"---":          {Key: "---", Name: "agent", Workdir: "/data/workspace", Base: true},
		";$(rm -rf /)": {Key: ";$(rm -rf /)", Name: "rm-rf", Workdir: "/data/sessions/rm-rf"},
		"$$$":          {Key: "$$$", Name: "agent", Workdir: "/data/workspace", Base: true},
	}
	for in, want := range cases {
		if got := testPane.Session(in); got != want {
			t.Errorf("Session(%q) = %+v, want %+v", in, got, want)
		}
	}
}

// The base session is pre-spawned by the entrypoint, so it must NOT take the
// lazy-spawn path — that keeps single-session delivery unchanged. Any per-chat
// session must be spawned on demand before the prompt lands.
func TestPaneDeliverScriptSpawnsOnlyLazySessions(t *testing.T) {
	h := testPane
	base := h.DeliverScript(Delivery{Session: h.Session("")})
	if strings.Contains(base, ensureSessionBin) {
		t.Errorf("the base session must not be spawned on delivery:\n%s", base)
	}
	if want := "set -e\n" + paneReviveScript(h.Session(""), wrapperLaunch(testWrapperBin, h.Session(""))) +
		launchRespawnScript(h.Session(""), wrapperLaunch(testWrapperBin, h.Session("")), false) +
		injectScript(h.Session("")); base != want {
		t.Errorf("default deliver script should be set -e plus the revive, launch-respawn and inject scripts:\n%s", base)
	}
	named := h.DeliverScript(Delivery{Session: h.Session("chat-xyz")})
	wantPrefix := "set -e\nPOSEIDON_WRAPPER=" + testWrapperBin + " POSEIDON_SESSION_KEY='chat-xyz' poseidon-ensure-session.sh chat-xyz\n"
	if !strings.HasPrefix(named, wantPrefix) {
		t.Errorf("a per-chat session must be spawned first, under set -e:\n%s", named)
	}
	if !strings.Contains(named, "tmux paste-buffer -p -b poseidon-inject -t =chat-xyz:") {
		t.Errorf("named deliver script must still paste:\n%s", named)
	}
}

// TestPaneInjectAndGuardInvariants keeps the script-level safety and ordering guards not
// exercised by the fake-tmux behavioral tests below.
func TestPaneInjectAndGuardInvariants(t *testing.T) {
	h := testPane
	id := "3fd0b3ac-9a1e-4c11-8b1a-000000000000"
	delivered := h.DeliverScript(Delivery{Session: h.Session(""), ID: id})
	receipt := receiptPath(id)
	if !strings.HasPrefix(delivered, `if [ -f "`+receipt+`" ]; then exit 0; fi`+"\n") {
		t.Errorf("delivery must be guarded by receipt first")
	}
	if failAt, wroteAt := strings.Index(delivered, "exit 7"), strings.LastIndex(delivered, "touch"); failAt < 0 || failAt > wroteAt {
		t.Errorf("unconfirmed failure exit must precede receipt write")
	}

	def := injectScript(h.Session(""))
	named := injectScript(h.Session("chat-xyz"))
	for _, want := range []string{
		`SUBMIT_MARK="/tmp/poseidon-submits/$(printf '%s' '/data/workspace' | md5sum | cut -d' ' -f1)"`,
		`grep -qF -- 'Pastedtext'`,
		`grep -qF -- 'Truncatedtext'`,
		DiagPrefix, "reason=%s", "stage=paste-not-landed", "stage=submit-not-confirmed",
		"stage=pane-not-agent", "composer=%s",
	} {
		if !strings.Contains(def, want) {
			t.Errorf("inject script missing %q", want)
		}
	}
	for _, want := range []string{
		`SUBMIT_MARK="/tmp/poseidon-submits/$(printf '%s' '/data/sessions/chat-xyz' | md5sum | cut -d' ' -f1)"`,
		"tmux capture-pane -pJt =chat-xyz: -S -200 2>/dev/null | " + ComposerFilter,
		"tmux capture-pane -pt =chat-xyz: 2>/dev/null | grep -qE '❯|bypass permissions'",
	} {
		if !strings.Contains(named, want) {
			t.Errorf("named inject script missing %q", want)
		}
	}
	if strings.Contains(def, "paste-buffer -p -d") {
		t.Error("paste-buffer must keep the buffer for re-paste retries (no -d)")
	}
	if rmAt, pasteAt := strings.Index(def, `rm -f "$SUBMIT_MARK"`), strings.Index(def, "paste-buffer"); rmAt < 0 || pasteAt < 0 || rmAt > pasteAt {
		t.Error("stale submit marker must be cleared before pasting")
	}
	clear := def[strings.Index(def, "clear_composer() {"):]
	clear = clear[:strings.Index(clear, "\n}")]
	if strings.Count(clear, "C-c") != 1 {
		t.Errorf("clear_composer must send exactly one C-c, got %d", strings.Count(clear, "C-c"))
	}
	if !strings.Contains(clear, "if [ \"$pasted\" = 0 ]; then\n    holds_prompt \"$(composer)\" || return 0") ||
		!strings.Contains(clear, "else\n    absent_from_composer && return 0") {
		t.Errorf("clear_composer must protect human drafts before first paste and require proven absence after")
	}
	kill := clear[strings.Index(clear, "for _ in $(seq 1 24); do"):]
	if sendAt, readAt := strings.Index(kill, "send-keys -t =agent: C-u"), strings.Index(kill, `cur="$(composer)"`); sendAt < 0 || readAt < 0 || sendAt > readAt {
		t.Error("C-u fallback must send kill before reading back")
	}
	loop := def[strings.Index(def, "for _ in $(seq 1 4); do"):]
	if clearAt, pasteAt := strings.Index(loop, "clear_composer"), strings.Index(loop, "tmux paste-buffer"); clearAt < 0 || pasteAt < 0 || clearAt > pasteAt {
		t.Error("clear_composer must precede paste-buffer")
	}
	abort := def[strings.LastIndex(def, `if [ "$delivered" != 1 ]; then`):]
	if clearAt, exitAt := strings.Index(abort, "clear_composer"), strings.Index(abort, "exit 7"); clearAt < 0 || exitAt < 0 || clearAt > exitAt {
		t.Error("abort path must clear_composer before exit 7")
	}
}

// The receipt has to outlive the pod, because the pod is designed to be deleted
// while idle: a container-local marker is gone by the time the vessel wakes with
// the prompt already in its conversation, and the retry double-posts it. So the
// path is PVC-backed, and the id is reduced to a charset that is safe both as a
// filename and inside a shell script.
func TestPaneReceiptPath(t *testing.T) {
	cases := map[string]string{
		"3fd0b3ac-9a1e-4c11-8b1a-0242ac120002": "${DATA_DIR:-/data}/.poseidon/delivered/3fd0b3ac-9a1e-4c11-8b1a-0242ac120002",
		"AbC-123":                              "${DATA_DIR:-/data}/.poseidon/delivered/AbC-123",
		"a b;$(rm x)":                          "${DATA_DIR:-/data}/.poseidon/delivered/abrmx-445f04932ddf",
		"":                                     "",
		"$;/..":                                "",
	}
	for in, want := range cases {
		if got := receiptPath(in); got != want {
			t.Errorf("receiptPath(%q) = %q, want %q", in, got, want)
		}
	}
	if got := testPane.Guard("script", ""); got != "script" {
		t.Errorf("an entry with no id must leave the script unwrapped, got:\n%s", got)
	}
	if got := testPane.ConfirmScript(""); got != "" {
		t.Errorf("an entry with no id cannot be confirmed after the fact, got %q", got)
	}
	{
		// Confirmation reads the receipt the guard writes; it never re-runs the delivery.
		h := testPane
		id := "3fd0b3ac-9a1e-4c11-8b1a-000000000000"
		got := h.ConfirmScript(id)
		if want := `test -f "` + receiptPath(id) + `"`; got != want {
			t.Errorf("ConfirmScript = %q, want %q", got, want)
		}
		for _, forbidden := range []string{"paste-buffer", "send-keys", "tmux"} {
			if strings.Contains(got, forbidden) {
				t.Errorf("confirmation must not touch the session (%q):\n%s", forbidden, got)
			}
		}
	}
}

// Poseidon's own pre-delivery work (fetching the attachments the prompt text
// names) is spliced in after the session exists and before the prompt lands, so
// a delivery stays one pod-exec and the files are there when the prompt naming
// them arrives.
func TestPaneDeliverScriptSetupRunsBeforeThePrompt(t *testing.T) {
	h := testPane
	got := h.DeliverScript(Delivery{
		Session: h.Session("chat-xyz"),
		Setup:   "poseidon_fetch_marker\n",
	})
	setupAt := strings.Index(got, "poseidon_fetch_marker")
	spawnAt := strings.Index(got, ensureSessionBin)
	pasteAt := strings.Index(got, "paste-buffer")
	if setupAt < 0 || spawnAt < 0 || pasteAt < 0 {
		t.Fatalf("deliver script missing a stage:\n%s", got)
	}
	if spawnAt > setupAt || setupAt > pasteAt {
		t.Errorf("setup must run after the spawn and before the paste:\n%s", got)
	}
	if plain := h.DeliverScript(Delivery{Session: h.Session("")}); strings.Contains(plain, "poseidon_fetch_marker") {
		t.Errorf("a delivery with no setup must be unchanged:\n%s", plain)
	}
	{
		// A pane whose agent exited is a bare shell: the revive must run before the paste.
		got := h.DeliverScript(Delivery{Session: h.Session("chat-xyz"), ID: "x-1"})
		if !strings.Contains(got, "/tmp/poseidon-agent-exited/") {
			t.Errorf("delivery must consult the wrapper's agent-exited marker:\n%s", got)
		}
		revive := strings.Index(got, "poseidon_exit_mark=")
		paste := strings.Index(got, "tmux paste-buffer")
		if revive < 0 || paste < 0 || revive > paste {
			t.Errorf("the revive must run BEFORE the paste:\n%s", got)
		}
	}
}

// A recorded model override splices a model-reconcile prefix into delivery: it
// writes the desired id into the session's .poseidon-model file BEFORE the
// spawn (so a lazy session launches on it with no respawn), then AFTER the spawn
// compares the live model to the desired one and respawns only that session's
// agent on a mismatch — applying the change from this next prompt.
func TestPaneDeliverScriptModelChange(t *testing.T) {
	h := testPane
	got := h.DeliverScript(Delivery{Session: h.Session("chat-xyz"), HasModel: true, Model: "model-2"})
	writeAt := strings.Index(got, "printf '%s' 'model-2' > '/data/sessions/chat-xyz'/.poseidon-model")
	spawnAt := strings.Index(got, "poseidon-ensure-session.sh chat-xyz")
	respawnAt := strings.Index(got, "tmux respawn-pane -k -t =chat-xyz:")
	pasteAt := strings.Index(got, "paste-buffer")
	if writeAt < 0 || spawnAt < 0 || respawnAt < 0 || pasteAt < 0 {
		t.Fatalf("model deliver script missing a stage:\n%s", got)
	}
	if writeAt >= spawnAt || spawnAt >= respawnAt || respawnAt >= pasteAt {
		t.Errorf("model stages out of order (write<spawn<respawn<paste):\n%s", got)
	}
	// The respawn relaunches via the same wrapper the spawn helper uses (so it
	// resumes the conversation with --continue on the new model), carrying the
	// routing key POSIX-escaped inside the respawn command's single-quoted arg.
	if !strings.Contains(got, testWrapperBin) {
		t.Errorf("respawn must relaunch via the harness wrapper:\n%s", got)
	}
	if !strings.Contains(got, `POSEIDON_SESSION_KEY='\''chat-xyz'\''`) {
		t.Errorf("respawn must carry the routing key so --continue resumes the right chat:\n%s", got)
	}

	// Reset-to-default (empty model) removes the file rather than writing it —
	// the respawn then falls back to the harness default.
	def := h.DeliverScript(Delivery{Session: h.Session(""), HasModel: true})
	if !strings.Contains(def, "rm -f '/data/workspace'/.poseidon-model") {
		t.Errorf("empty-model deliver must remove the override file:\n%s", def)
	}
	if !strings.Contains(def, "tmux respawn-pane -k -t =agent:") {
		t.Errorf("default-session model change must respawn the base session:\n%s", def)
	}
	{
		// Model AND effort kill the pane once: two respawns relaunch the agent while it boots.
		got := h.DeliverScript(Delivery{
			Session: h.Session("chat-xyz"), HasModel: true, Model: "model-2", HasEffort: true, Effort: "high",
		})
		if n := strings.Count(got, `if [ -n "$poseidon_relaunch" ]`); n != 1 {
			t.Errorf("config respawn count = %d, want 1:\n%s", n, got)
		}
	}
	{
		// Neither dial recorded: no respawn machinery at all.
		got := h.DeliverScript(Delivery{Session: h.Session("chat-xyz")})
		if strings.Contains(got, "poseidon_relaunch") {
			t.Errorf("an unchanged chat must not compare markers:\n%s", got)
		}
	}
}

// A recorded effort override rides the same two stages as a model change — the
// on-PVC file before the spawn, the marker comparison after it — and an empty
// level is WRITTEN rather than removed, because "no --effort flag" is a choice an
// absent file cannot express.
func TestPaneDeliverScriptEffortChange(t *testing.T) {
	h := testPane
	got := h.DeliverScript(Delivery{Session: h.Session("chat-xyz"), HasEffort: true, Effort: "max"})
	writeAt := strings.Index(got, "printf '%s' 'max' > '/data/sessions/chat-xyz'/.poseidon-effort")
	spawnAt := strings.Index(got, "poseidon-ensure-session.sh chat-xyz")
	respawnAt := strings.Index(got, "tmux respawn-pane -k -t =chat-xyz:")
	if writeAt < 0 || spawnAt < 0 || respawnAt < 0 {
		t.Fatalf("effort deliver script missing a stage:\n%s", got)
	}
	if writeAt >= spawnAt || spawnAt >= respawnAt {
		t.Errorf("effort stages out of order (write<spawn<respawn):\n%s", got)
	}
	if !strings.Contains(got, "[ -f '/data/sessions/chat-xyz'/.poseidon-effort-active ]") {
		t.Errorf("effort respawn must gate on the marker's existence, not its emptiness:\n%s", got)
	}

	def := h.DeliverScript(Delivery{Session: h.Session(""), HasEffort: true})
	if !strings.Contains(def, "printf '%s' '' > '/data/workspace'/.poseidon-effort") {
		t.Errorf("reset-to-default must write an empty override file:\n%s", def)
	}
}

// injectFake runs the real inject script against a fake tmux, so the branch that
// decides between "re-paste" and "give up" is exercised as bash rather than as
// string assertions. composer is what `capture-pane -pJ` returns (the composer
// read), pane is what `capture-pane -p` returns (the readiness / agent check),
// and submitOnEnter makes Enter touch the submit marker the way the
// UserPromptSubmit hook does. sleep is stubbed out so the bounded loops run at
// full speed.
func injectFake(t *testing.T, s Session, composer, pane string, submitOnEnter bool) (calls []string, exit int) {
	t.Helper()
	return injectFakeScript(t, s, injectScript(s), composer, pane, submitOnEnter)
}

// injectFakeScript runs any pane harness's inject script against the fake tmux.
func injectFakeScript(t *testing.T, s Session, script, composer, pane string, submitOnEnter bool) (calls []string, exit int) {
	t.Helper()
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("bash not available")
	}
	dir := t.TempDir()
	log := filepath.Join(dir, "tmux.log")
	shim := "#!/bin/bash\nprintf '%s\\n' \"$*\" >> " + log + "\n" +
		"case \"$*\" in\n" +
		"  capture-pane*-pJt*) cat " + filepath.Join(dir, "composer") + " ;;\n" +
		"  capture-pane*) cat " + filepath.Join(dir, "pane") + " ;;\n"
	if submitOnEnter {
		shim += "  *send-keys*Enter*) mkdir -p \"$(dirname \"$SUBMIT_MARK_FAKE\")\"; " +
			": > \"$SUBMIT_MARK_FAKE\"; " +
			"printf '%s' \"$SUBMIT_HASH_FAKE\" > \"${SUBMIT_MARK_FAKE}.prompt\" ;;\n"
	}
	shim += "esac\nexit 0\n"
	for name, body := range map[string]string{
		"tmux":  shim,
		"sleep": "#!/bin/bash\nexit 0\n",
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for name, body := range map[string]string{"composer": composer, "pane": pane} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	mark := "/tmp/poseidon-submits/" + md5Hex(s.Workdir)
	const fixturePrompt = "a fixture prompt for the delivery script\n"
	cmd := exec.Command(bash, "-c", script)
	cmd.Stdin = strings.NewReader(fixturePrompt)
	cmd.Env = append(prependPath(os.Environ(), dir), "SUBMIT_MARK_FAKE="+mark, "SUBMIT_HASH_FAKE="+squeezedSHA256(fixturePrompt))
	out, err := cmd.CombinedOutput()
	_ = os.Remove(mark)
	_ = os.Remove(mark + ".prompt")
	if exitErr, ok := errors.AsType[*exec.ExitError](err); ok {
		exit = exitErr.ExitCode()
	} else if err != nil {
		t.Fatalf("inject script failed to run: %v\n%s", err, out)
	}
	t.Logf("exit=%d output=%s", exit, out)
	raw, err := os.ReadFile(log)
	if err != nil {
		t.Fatalf("no tmux calls recorded: %v", err)
	}
	for line := range strings.SplitSeq(strings.TrimSpace(string(raw)), "\n") {
		if line != "" {
			calls = append(calls, line)
		}
	}
	return calls, exit
}

// prependPath puts dir first on PATH in a copy of env, so the fake tmux shadows
// the real one for the script under test.
//
// It rewrites the entry in place rather than reading PATH back with os.Getenv,
// because hack/check-env-example.sh greps every .go file under pkg/ for
// os.Getenv call sites and would demand PATH be documented as a deployment knob.
func prependPath(env []string, dir string) []string {
	out := append([]string(nil), env...)
	sep := string(os.PathListSeparator)
	for i, kv := range out {
		if rest, ok := strings.CutPrefix(kv, "PATH="); ok {
			out[i] = "PATH=" + dir + sep + rest
			return out
		}
	}
	return append(out, "PATH="+dir)
}

// md5Hex mirrors the submit marker's key (md5 of the session workdir) so the
// fake hook writes the file the script is watching.
func md5Hex(s string) string { return fmt.Sprintf("%x", md5.Sum([]byte(s))) }

func squeezedSHA256(s string) string {
	sq := strings.Map(func(r rune) rune {
		if r < 128 && unicode.IsSpace(r) {
			return -1
		}
		return r
	}, s)
	sum := sha256.Sum256([]byte(sq))
	return hex.EncodeToString(sum[:])
}

func countCalls(calls []string, needle string) int {
	n := 0
	for _, c := range calls {
		if strings.Contains(c, needle) {
			n++
		}
	}
	return n
}

// The bug this file's whole verification design exists to prevent, reproduced at
// the shell level: a composer the script cannot LOCATE (no "❯" anywhere in the
// capture — a composer taller than the capture window, or a TUI mid-redraw) used
// to read as "the paste was swallowed" AND as "there is nothing of ours to
// clear". Both halves failing the same way turned every retry into a
// concatenation: 4 pastes per exec with Enter never sent once, times the
// operator's 8 attempts — the ~30 stacked copies a user finds in the pane after
// a vessel wakes, with the message never delivered.
//
// So an unlocatable composer must paste ONCE and press Enter, because the submit
// marker is the authority and needs no fingerprint.
func TestPaneInjectScriptDoesNotStackPastesOnAnUnlocatableComposer(t *testing.T) {
	s := testPane.Session("")
	// A pane whose composer has grown past the top of the capture window: only
	// wrapped continuation rows and the footer are left, so there is no anchor.
	blind := "  a wrapped continuation row of the pasted prompt\n  and another\n"
	pane := "  ⏵⏵ bypass permissions on (shift+tab to cycle) · esc to interrupt\n"

	calls, exit := injectFake(t, s, blind, pane, false)
	if got := countCalls(calls, "paste-buffer"); got != 1 {
		t.Errorf("an unlocatable composer must be pasted into exactly once, got %d pastes:\n%s",
			got, strings.Join(calls, "\n"))
	}
	// An Enter fired before the paste settles is swallowed, so it must be retried.
	if got := countCalls(calls, "Enter"); got != 8 {
		t.Errorf("Enter must be sent and retried 8 times — the submit marker needs no fingerprint, got %d:\n%s",
			got, strings.Join(calls, "\n"))
	}
	if got := countCalls(calls, "C-c"); got == 0 {
		t.Errorf("the abandoned copy must be cleared out of the composer:\n%s", strings.Join(calls, "\n"))
	}
	if exit != 7 {
		t.Errorf("an unconfirmed delivery must exit 7 so the queue retries, got %d", exit)
	}

	// And with the hook answering, the same unreadable pane is a DELIVERY — the
	// case that used to burn all 8 attempts and then tell the sender their
	// message was never sent.
	calls, exit = injectFake(t, s, blind, pane, true)
	if exit != 0 {
		t.Errorf("a submit marker must confirm delivery even when the composer cannot be read, got exit %d:\n%s",
			exit, strings.Join(calls, "\n"))
	}
	if got := countCalls(calls, "paste-buffer"); got != 1 {
		t.Errorf("a confirmed delivery must paste once, got %d:\n%s", got, strings.Join(calls, "\n"))
	}
	// An unrelated submission hash in .prompt must never confirm our delivery.
	mark := "/tmp/poseidon-submits/" + md5Hex(s.Workdir)
	if err := os.MkdirAll("/tmp/poseidon-submits", 0o755); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Remove(mark); _ = os.Remove(mark + ".prompt") })
	unrelatedDir := t.TempDir()
	unrelatedShim := "#!/bin/bash\ncase \"$*\" in\n" +
		"  capture-pane*-pJt*) printf '%s' " + shQuote(blind) + " ;;\n" +
		"  capture-pane*) printf '%s' " + shQuote(pane) + " ;;\n" +
		"  *send-keys*Enter*) : > " + shQuote(mark) + "; printf '%s' 'deadbeef' > " + shQuote(mark+".prompt") + " ;;\n" +
		"esac\nexit 0\n"
	for name, body := range map[string]string{"tmux": unrelatedShim, "sleep": "#!/bin/bash\nexit 0\n"} {
		if err := os.WriteFile(filepath.Join(unrelatedDir, name), []byte(body), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	uCmd := exec.Command("bash", "-c", injectScript(s))
	uCmd.Stdin = strings.NewReader("our prompt\n")
	uCmd.Env = prependPath(os.Environ(), unrelatedDir)
	if err := uCmd.Run(); err == nil {
		t.Error("an unrelated submission marker hash must not confirm delivery")
	}
}

// The legitimate recovery must survive the fix: a paste that genuinely evaporated
// into a still-initializing TUI leaves a composer that is LOCATABLE and empty,
// and that — unlike an unreadable one — is real evidence to paste again. Nothing
// is in the composer, so nothing is cleared either.
func TestPaneInjectScriptRepastesWhenTheComposerIsProvenEmpty(t *testing.T) {
	empty := "❯\n────────────────────────────────────────\n  ⏵⏵ bypass permissions on\n"
	pane := "❯\n  ⏵⏵ bypass permissions on\n"
	calls, exit := injectFake(t, testPane.Session(""), empty, pane, false)
	if got := countCalls(calls, "paste-buffer"); got != 4 {
		t.Errorf("a proven-empty composer must exhaust the bounded re-paste loop, got %d pastes:\n%s",
			got, strings.Join(calls, "\n"))
	}
	if got := countCalls(calls, "C-c"); got != 0 {
		t.Errorf("nothing was in the composer, so nothing may be cleared:\n%s", strings.Join(calls, "\n"))
	}
	if exit != 7 {
		t.Errorf("exit = %d, want 7", exit)
	}
}

// Enter is withheld for exactly one reason: the pane no longer looks like the
// agent's. Pasting prompt text into a pane that fell back to a bare shell is
// survivable; following it with a newline runs the text as commands. This is a
// stronger gate than the fingerprint check it replaced — a shell echoes what was
// pasted, so a fingerprint match was satisfiable there.
func TestPaneInjectScriptWithholdsEnterFromANonAgentPane(t *testing.T) {
	trust := " Trust this folder?\n /data/sessions/x\n ❯ No, exit\n   Yes, I trust this folder\n enter to confirm\n"
	for _, tc := range []struct {
		name, pane string
		exited     bool
		gateKeys   int
		enters     int
	}{
		{name: "bare shell", pane: "agent@vessel:/data/workspace$ Hello Poseidon, please look at PR 5254.\n"},
		{name: "trust dialog, its cursor on No", pane: trust, gateKeys: 40},
		{name: "trust dialog, Yes chosen", pane: strings.Replace(trust, "   Yes", " ❯ Yes", 1), gateKeys: 40, enters: 40},
		{name: "shell under an exited agent's screen", pane: "❯ No, exit\nagent@vessel:/data/sessions/x$ \n", exited: true},
	} {
		s := testPane.Session("")
		if tc.exited {
			mark := filepath.Join(AgentExitedDir, md5Hex(s.Workdir))
			if err := os.MkdirAll(AgentExitedDir, 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(mark, nil, 0o644); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = os.Remove(mark) })
		}
		calls, exit := injectFake(t, s, "", tc.pane, false)
		if got := countCalls(calls, "paste-buffer"); got != 0 {
			t.Errorf("%s: a pane that is not the agent's must never be pasted into:\n%s", tc.name, strings.Join(calls, "\n"))
		}
		if got := countCalls(calls, "Enter"); got != tc.enters {
			t.Errorf("%s: %d Enters, want %d (only a gate's chosen answer):\n%s", tc.name, got, tc.enters, strings.Join(calls, "\n"))
		}
		if got := countCalls(calls, "send-keys -t =agent: Down"); got != tc.gateKeys {
			t.Errorf("%s: %d gate answers, want %d", tc.name, got, tc.gateKeys)
		}
		if exit != 7 {
			t.Errorf("%s: exit = %d, want 7", tc.name, exit)
		}
		if tc.exited {
			_ = os.Remove(filepath.Join(AgentExitedDir, md5Hex(s.Workdir)))
		}
	}
	// Guard must fail without writing a receipt when the guarded action fails without set -e.
	dataDir := t.TempDir()
	cmd := exec.Command("bash", "-c", testPane.Guard("false", "guard-fail-id"))
	cmd.Env = append(os.Environ(), "DATA_DIR="+dataDir)
	if err := cmd.Run(); err == nil {
		t.Error("Guard(false) must exit non-zero")
	}
	if _, err := os.Stat(filepath.Join(dataDir, ".poseidon/delivered/guard-fail-id")); err == nil {
		t.Error("Guard(false) must not write a receipt")
	}
	if receiptPath("a_b") == receiptPath("ab") {
		t.Errorf("receiptPath collided: a_b and ab both mapped to %q", receiptPath("a_b"))
	}
}

// The composer is a multi-ROW block, not a line: the TUI word-wraps long input and
// draws each row itself, so capture-pane's -J never rejoins them. A fingerprint
// straddling a wrap point — which is every prompt whose opening words include a
// URL — was invisible to the old single-line match, so a paste that HAD landed
// read as swallowed and got re-pasted until the queue gave up. The filter must
// rejoin the wrapped rows (whitespace-squeezed: a long token is split mid-word
// with no hyphen), stop at the closing divider, and anchor on the LAST ❯ row.
func TestPaneComposerFilterRejoinsWrappedRows(t *testing.T) {
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("bash not available")
	}
	// Shaped like a live pane: an 80-column composer holding one pasted message
	// that opens with a long URL, under a transcript that quotes it back.
	pane := strings.Join([]string{
		"❯ an earlier message still in the transcript",
		"────────────────────────────────────────────────────────────────────────────────",
		"❯ here you go",
		"  https://docs.example.com/guides/ne/security-private-endpoint/?cloud-provider",
		"  =gcp&utm_source=newsletter&utm_campaign=campaign_000001",
		"  it's related to the private endpoint.                                        ",
		"────────────────────────────────────────────────────────────────────────────────",
		"  ⏵⏵ bypass permissions on (shift+tab to cycle) · esc to interrupt",
	}, "\n") + "\n"

	cmd := exec.Command(bash, "-c", ComposerFilter)
	cmd.Stdin = strings.NewReader(pane)
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("composer filter failed: %v", err)
	}
	block := string(out)

	// The fingerprint the delivery script keys on: the prompt's leading
	// printable-ASCII run, squeezed. It spans the composer's first wrap point.
	if fp := "hereyougohttps://docs.example."; !strings.Contains(block, fp) {
		t.Errorf("wrapped fingerprint %q must be found in the composer block:\n%s", fp, block)
	}
	// The URL is split mid-token across two rows; squeezing must make it whole.
	if url := "security-private-endpoint/?cloud-provider=gcp"; !strings.Contains(block, url) {
		t.Errorf("mid-token wrap %q must be rejoined:\n%s", url, block)
	}
	// Chrome below the composer is excluded, so the footer can't satisfy a check.
	if strings.Contains(block, "bypasspermissions") {
		t.Errorf("the block must stop at the closing divider:\n%s", block)
	}
	// History above the composer is excluded, so a quoted-back copy of the same
	// message can't stand in for a paste that never landed.
	if strings.Contains(block, "earliermessage") {
		t.Errorf("the block must start at the LAST composer row:\n%s", block)
	}
}

// Interrupt, approve and kill all target one session and all tolerate its
// absence — a slept chat session was never re-spawned, and erroring on that
// would turn a harmless no-op into a failed reconcile. Killing is refused for
// the base session by the caller, not here: this is the mechanism, not the
// policy.
func TestPaneSessionControlScripts(t *testing.T) {
	h := testPane
	if got, want := h.InterruptScript(h.Session("")), "tmux send-keys -t =agent: Escape 2>/dev/null || true"; got != want {
		t.Errorf("default InterruptScript mismatch:\n got: %q\nwant: %q", got, want)
	}
	if got, want := h.InterruptScript(h.Session("chat.1:2")), "tmux send-keys -t =chat-1-2: Escape 2>/dev/null || true"; got != want {
		t.Errorf("named InterruptScript mismatch:\n got: %q\nwant: %q", got, want)
	}
	if got, want := h.KillScript(h.Session("chat.1:2")), "tmux kill-session -t =chat-1-2 2>/dev/null || true"; got != want {
		t.Errorf("KillScript mismatch:\n got: %q\nwant: %q", got, want)
	}
	// The plan gate's first option is the affirmative one; select it explicitly
	// so a moved cursor can't turn an approval into a rejection.
	approve := h.ApproveScript(h.Session(""))
	if !strings.Contains(approve, "tmux send-keys -t =agent: 1 ") || !strings.Contains(approve, "Enter") {
		t.Errorf("ApproveScript must select option 1 and confirm:\n%s", approve)
	}
	{
		if got, want := ensureSessionScript(testPane.Session("chat.1:2")),
			"POSEIDON_SESSION_KEY='chat.1:2' poseidon-ensure-session.sh chat-1-2"; got != want {
			t.Errorf("spawn mismatch:\n got: %q\nwant: %q", got, want)
		}
	}
	{
		// Compaction rides the paste-and-verify path, aimed at the clicked session.
		got := h.CompactScript(h.Session("chat.1:2"))
		if !strings.Contains(got, "printf '%s' '/compact' |") {
			t.Errorf("the command must be fed to the inject path on stdin:\n%s", got)
		}
		if !strings.Contains(got, "tmux paste-buffer -p -b poseidon-inject -t =chat-1-2:") {
			t.Errorf("compaction must paste into the clicked session:\n%s", got)
		}
		if !strings.Contains(got, "tmux send-keys -t =chat-1-2: Enter") {
			t.Errorf("a pasted command still has to be submitted:\n%s", got)
		}
	}
	{
		// Option index 0 sends no Down, or it would walk past the picked option.
		s := h.Session("")

		first := h.SelectOptionScript(s, 0)
		if strings.Contains(first, "Down") {
			t.Errorf("index 0 must not move the cursor:\n%s", first)
		}
		if !strings.Contains(first, "Enter") {
			t.Errorf("index 0 must confirm:\n%s", first)
		}

		third := h.SelectOptionScript(s, 2)
		if got := strings.Count(third, " Down "); got != 2 {
			t.Errorf("index 2 sent %d Down keys, want 2:\n%s", got, third)
		}
		if !strings.Contains(third, " Enter ") {
			t.Errorf("index 2 must confirm:\n%s", third)
		}
		if !strings.Contains(third, s.Name) {
			t.Errorf("script must target the session pane:\n%s", third)
		}
	}
}

// The scripts are nontrivial embedded bash (functions, nested loops, command
// substitutions); a syntax slip would fail every delivery at exec time. Guard
// them with `bash -n` when bash is available.
func TestPaneScriptsShellSyntax(t *testing.T) {
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("bash not available")
	}
	h := testPane
	scripts := map[string]string{
		"default": h.DeliverScript(Delivery{Session: h.Session("")}),
		"full": h.DeliverScript(Delivery{
			Session:  h.Session("chat.1:2"),
			ID:       "3fd0b3ac-9a1e-4c11-8b1a-0242ac120002",
			Setup:    "curl -sf 'https://example.invalid/x' -o '/tmp/x' || echo 'poseidon: fetch failed' >&2\n",
			Model:    "model-2",
			HasModel: true,
		}),
		"confirm":   h.ConfirmScript("3fd0b3ac-9a1e-4c11-8b1a-0242ac120002"),
		"ready":     h.ReadyScript(),
		"interrupt": h.Guard(h.InterruptScript(h.Session("")), "id-1"),
		"approve":   h.Guard(h.ApproveScript(h.Session("")), "id-2"),
		"compact":   h.Guard(h.CompactScript(h.Session("chat.1:2")), "id-3"),
		"kill":      h.KillScript(h.Session("chat-xyz")),
	}
	for name, script := range scripts {
		cmd := exec.Command(bash, "-n")
		cmd.Stdin = strings.NewReader(script)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Errorf("%s script has a bash syntax error: %v\n%s\n--- script ---\n%s", name, err, out, script)
		}
	}
}

// The happy path still records the receipt, and re-running the guard for the
// same entry is then a no-op: at-least-once retries must deliver once.
func TestPaneGuardRecordsTheReceiptAndThenShortCircuits(t *testing.T) {
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("bash not available")
	}
	dataDir := t.TempDir()
	id := "3fd0b3ac-9a1e-4c11-8b1a-0242ac120002"
	script := testPane.Guard("echo ran", id)

	run := func() string {
		cmd := exec.Command(bash, "-c", "set -e\n"+script)
		cmd.Env = append(os.Environ(), "DATA_DIR="+dataDir)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("guard failed: %v\n%s", err, out)
		}
		return string(out)
	}
	if got := run(); !strings.Contains(got, "ran") {
		t.Fatalf("first run must execute the action, got %q", got)
	}
	if _, err := os.Stat(filepath.Join(dataDir, ".poseidon", "delivered", id)); err != nil {
		t.Fatalf("receipt not recorded: %v", err)
	}
	if got := run(); strings.Contains(got, "ran") {
		t.Errorf("second run must short-circuit on the receipt, got %q", got)
	}
	{
		// A failing action must never write the receipt so the retry loop retries it.
		failID := "3fd0b3ac-9a1e-4c11-8b1a-0242ac120003"
		cmd := exec.Command(bash, "-c", "set -e\n"+testPane.Guard("exit 7", failID))
		cmd.Env = append(os.Environ(), "DATA_DIR="+dataDir)
		if err := cmd.Run(); err == nil {
			t.Fatal("guarded failing action unexpectedly succeeded")
		}
		if _, err := os.Stat(filepath.Join(dataDir, ".poseidon", "delivered", failID)); !os.IsNotExist(err) {
			t.Fatalf("failed action wrote receipt: %v", err)
		}
	}
	{
		// An unwritable receipt (full PVC) must exit ReceiptUnwritableExit: it landed, so no re-paste.
		bash, err := exec.LookPath("bash")
		if err != nil {
			t.Skip("bash not available")
		}
		if os.Geteuid() == 0 {
			t.Skip("root ignores the directory mode this test relies on")
		}
		dataDir := t.TempDir()
		if err := os.Chmod(dataDir, 0o500); err != nil {
			t.Fatalf("chmod: %v", err)
		}
		t.Cleanup(func() { _ = os.Chmod(dataDir, 0o700) })

		h := testPane
		script := h.Guard("echo landed", "3fd0b3ac-9a1e-4c11-8b1a-0242ac120002")
		cmd := exec.Command(bash, "-c", "set -e\n"+script)
		cmd.Env = append(os.Environ(), "DATA_DIR="+dataDir)
		out, err := cmd.CombinedOutput()

		var exitErr *exec.ExitError
		if !errors.As(err, &exitErr) {
			t.Fatalf("guard should have failed on the unwritable receipt, got err=%v\n%s", err, out)
		}
		if got := exitErr.ExitCode(); got != ReceiptUnwritableExit {
			t.Errorf("exit code = %d, want ReceiptUnwritableExit (%d)\n%s", got, ReceiptUnwritableExit, out)
		}
		// The guarded action itself must still have run — that is the whole point of
		// distinguishing the two failures.
		if !strings.Contains(string(out), "landed") {
			t.Errorf("the guarded action must run before the receipt write:\n%s", out)
		}
	}
}

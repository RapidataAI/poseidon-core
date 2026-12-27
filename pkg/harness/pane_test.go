package harness

import (
	"os"
	"os/exec"
	"strings"
	"testing"
)

// A capture of an 80-column pane: earlier transcript turns, then a composer holding a wrapped prompt.
func TestComposerFilterReadsTheComposerOnly(t *testing.T) {
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("bash not available")
	}
	const want = "❯Fixturepromptthatislongenoughtowrapacrosstwocomposerrowsinaneightycolumnpane," +
		"https://example.com/a/very/long/url/that/keeps/going/and/goingsecondline"
	capture, err := os.ReadFile("testdata/composer-wrapped.txt")
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(bash, "-c", ComposerFilter)
	cmd.Stdin = strings.NewReader(string(capture))
	out, err := cmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.TrimSpace(string(out)); got != want {
		t.Errorf("composer = %q\nwant      %q", got, want)
	}
}

type scriptCheck struct {
	what, script, substr string
	want                 bool
}

// Every pane harness rides paneInjectScript with its own
// wrapper, composer filter, keystrokes, model/effort rules, and PVC receipt guard.
func TestPaneHarnessScripts(t *testing.T) {
	const id = "3fd0b3ac-9a1e-4c11-8b1a-000000000000"
	bash, _ := exec.LookPath("bash")

	for _, tc := range []struct {
		name         string
		h            Harness
		wrapper      string
		model        string
		defaultModel string
		effortResp   bool
		noApprove    bool
		pasteCompact bool
		branches     bool
		extra        func(base, named, model, effort, interrupt string) []scriptCheck
	}{
		{
			name: "fork and rewind hooks", h: testPane, wrapper: testWrapperBin,
			model: "model-2", defaultModel: "test-1", effortResp: true, pasteCompact: true, branches: true,
			extra: func(_, _, _, _, _ string) []scriptCheck {
				fork := testPane.DeliverScript(Delivery{Session: testPane.Session("chat-xyz"), ForkFrom: "/data/workspace",
					RewindNonce: "nonce-zz9", RewindAt: "a2"})
				staged := fork[:strings.Index(fork, ensureSessionBin)]
				restart := fork[strings.Index(fork, ensureSessionBin):]
				return []scriptCheck{
					{"the fork is staged before the session spawns", staged, "test-fork-mark '/data/workspace'", true},
					{"the rewind records its cut point after the spawn", restart, "test-rewind-mark 'a2'\ntmux respawn-pane -k -t =chat-xyz:", true},
					{"the rewind runs once per nonce", restart, "printf '%s' 'nonce-zz9' > '/data/sessions/chat-xyz'/.poseidon-rewind-done", true},
				}
			},
		},
		{
			name: "plain", h: testPlainPane, wrapper: testPlainBin,
			model: "plain-2", defaultModel: "plain-1", noApprove: true, pasteCompact: true,
			extra: func(base, _, _, effort, interrupt string) []scriptCheck {
				return []scriptCheck{
					{"waits before each paste", base, testPreInject, true},
					{"never clears composer with Ctrl-C", base, " C-c", false},
					{"clears composer with its kill keys", base, " C-u BSpace", true},
					{"effort change does not write override", effort, ".poseidon-effort", false},
					{"interrupt is the harness's own", interrupt, testInterrupted + " 'chat-xyz'", true},
				}
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := tc.h
			base := h.DeliverScript(Delivery{Session: h.Session(""), ID: id})
			named := h.DeliverScript(Delivery{Session: h.Session("chat-xyz"), ID: id})
			model := h.DeliverScript(Delivery{Session: h.Session("chat-xyz"), ID: id, Model: tc.model, HasModel: true})
			effort := h.DeliverScript(Delivery{Session: h.Session("chat-xyz"), ID: id, Effort: "max", HasEffort: true})
			reset := h.DeliverScript(Delivery{Session: h.Session("chat-xyz"), ID: id, HasModel: true})
			fork := h.DeliverScript(Delivery{Session: h.Session("chat-xyz"), ID: id, ForkFrom: "/data/workspace", RewindNonce: "nonce-zz9"})
			interrupt := h.InterruptScript(h.Session("chat-xyz"))

			checks := []scriptCheck{
				{"receipt short-circuits", base, `if [ -f "` + receiptPath(id) + `" ]; then exit 0; fi`, true},
				{"base session never spawned", base, ensureSessionBin, false},
				{"dead pane revived with wrapper", base, "respawn-pane -k -t =agent: -c '/data/workspace' '" + tc.wrapper + "'", true},
				{"per-chat spawned with wrapper", named, "POSEIDON_WRAPPER=" + tc.wrapper + " POSEIDON_SESSION_KEY='chat-xyz' " + ensureSessionBin + " chat-xyz", true},
				{"model override written to PVC", model, "printf '%s' '" + tc.model + "' > '/data/sessions/chat-xyz'/.poseidon-model", true},
				{"model respawn uses harness wrapper", model, "tmux respawn-pane -k -t =chat-xyz: -c '/data/sessions/chat-xyz' 'POSEIDON_SESSION_KEY='\\''chat-xyz'\\'' " + tc.wrapper + " '\\''/data/sessions/chat-xyz'\\'''", true},
				{"submit marker keyed on session", named, "printf '%s' '/data/sessions/chat-xyz' | md5sum", true},
				{"effort respawn matches capability", effort, "poseidon_relaunch=1", tc.effortResp},
				{"fork staged only by a forking harness", fork, "test-fork-mark", tc.branches},
				{"rewind only on a rewinding harness", fork, "nonce-zz9", tc.branches},
			}
			if tc.defaultModel != "" {
				checks = append(checks, scriptCheck{"reset compares against default model", reset, `printf '%s' "${POSEIDON_MODEL:-` + tc.defaultModel + `}"`, true})
			}
			if tc.extra != nil {
				checks = append(checks, tc.extra(base, named, model, effort, interrupt)...)
			}
			for _, c := range checks {
				if strings.Contains(c.script, c.substr) != c.want {
					t.Errorf("%s: contains %q = %v, want %v", c.what, c.substr, !c.want, c.want)
				}
			}
			if tc.noApprove && h.ApproveScript(h.Session("")) != "true" {
				t.Errorf("no plan-review dialog: ApproveScript = %q, want true", h.ApproveScript(h.Session("")))
			}
			if tc.pasteCompact && !strings.Contains(h.CompactScript(h.Session("")), "printf '%s' '/compact' | (") {
				t.Errorf("compaction must go through the verified paste path")
			}
			if bash == "" {
				return
			}
			for sname, script := range map[string]string{
				"base": base, "named": named, "model": model, "effort": effort,
				"compact":   h.Guard(h.CompactScript(h.Session("chat.1:2")), "id-3"),
				"interrupt": h.Guard(interrupt, "id-4"),
			} {
				cmd := exec.Command(bash, "-n")
				cmd.Stdin = strings.NewReader(script)
				if out, err := cmd.CombinedOutput(); err != nil {
					t.Errorf("%s script bash syntax error: %v\n%s", sname, err, out)
				}
			}
		})
	}
}

func TestPaneInjectAgainstAFakePane(t *testing.T) {
	footer := "  plain-1 · high · /data/workspace · bypass permissions\n"
	composer := func(row string) string {
		return "────────────────\n❯ " + row + "\n────────────────\n" + footer
	}
	shell := "agent@vessel:/data/workspace$ a fixture prompt for the delivery\n"
	planFooter := "  plain-1 · /data/workspace · Read only\n"
	pane, plain := testPane.Session(""), testPlainPane.Session("")

	for _, tc := range []struct {
		name, composer, pane string
		s                    Session
		dialect              paneDialect
		submit, noCtrlC      bool
		exit, pastes, enters int
	}{
		{"submit marker", composer("a fixture prompt for the delivery"), footer, pane, dialectOf(testPane), true, false, 0, 1, -1},
		{"collapsed paste", composer("[Pasted text #1 3511 chars]"), footer, pane, dialectOf(testPane), true, false, 0, 1, -1},
		{"shell gets no Enter", "", shell, pane, dialectOf(testPane), false, false, 7, -1, 0},
		{"plan-mode footer", composer("a fixture prompt for the delivery"), planFooter, plain, dialectOf(testPlainPane), true, true, 0, 1, -1},
		{"paste label without Ctrl-C", composer("[Pasted Content 2311 chars]"), planFooter, plain, dialectOf(testPlainPane), true, true, 0, 1, -1},
		{"shell gets no Enter or Ctrl-C", "", shell, plain, dialectOf(testPlainPane), false, true, 7, -1, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls, exit := injectFakeScript(t, tc.s, paneInjectScript(tc.s, tc.dialect), tc.composer, tc.pane, tc.submit)
			if exit != tc.exit {
				t.Errorf("exit %d, want %d:\n%s", exit, tc.exit, strings.Join(calls, "\n"))
			}
			if tc.pastes >= 0 && countCalls(calls, "paste-buffer") != tc.pastes {
				t.Errorf("%d pastes, want %d", countCalls(calls, "paste-buffer"), tc.pastes)
			}
			if tc.enters >= 0 && countCalls(calls, "Enter") != tc.enters {
				t.Errorf("%d Enters, want %d", countCalls(calls, "Enter"), tc.enters)
			}
			if tc.noCtrlC && countCalls(calls, "C-c") != 0 {
				t.Errorf("Ctrl-C reached the pane:\n%s", strings.Join(calls, "\n"))
			}
		})
	}
}

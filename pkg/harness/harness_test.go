package harness

import (
	"strings"
	"testing"
)

// Install refuses a set it could not drive, and freezes on the first that it can.
func TestInstall(t *testing.T) {
	broken := Pane(PaneSpec{Name: "broken", Caps: map[Capability]Support{}})
	for _, tc := range []struct {
		name string
		hs   []Harness
		want string
	}{
		{"duplicate", []Harness{testPane, testPane}, "installed twice"},
		{"incomplete harness", []Harness{testPane, broken}, "mandatory capability"},
		{"already frozen", []Harness{testPane}, "already installed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := Install(tc.hs...); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("Install = %v, want an error naming %q", err, tc.want)
			}
		})
	}
}

// A protocol harness runs its own wrapper and deliver helper inside the PVC receipt guard pane harnesses use.
func TestProtocolHarnessScripts(t *testing.T) {
	const id = "3fd0b3ac-9a1e-4c11-8b1a-000000000000"
	tests := []struct {
		h                   Harness
		wrapper, deliverBin string
		model               string
		compactKey, pane    string
	}{
		{testProtocol, testProtoBin, testDeliverBin, "model-2", "chat.1:2", "chat-1-2"},
	}
	for _, tt := range tests {
		t.Run(tt.h.Name(), func(t *testing.T) {
			h := tt.h
			base := h.DeliverScript(Delivery{Session: h.Session(""), ID: id})
			named := h.DeliverScript(Delivery{Session: h.Session("chat-xyz"), ID: id})
			model := h.DeliverScript(Delivery{Session: h.Session("chat-xyz"), ID: "x-1", Model: tt.model, HasModel: true})
			compact := h.CompactScript(h.Session(tt.compactKey))
			last := h.DeliverScript(Delivery{Session: h.Session(""), ID: id, LastAttempt: true})
			fork := h.DeliverScript(Delivery{Session: h.Session("chat-xyz"), ID: id, ForkFrom: "/data/workspace", ForkAt: "t:1"})
			staged := fork[:strings.Index(fork, ensureSessionBin)]
			for _, c := range []struct {
				what, script, substr string
				want                 bool
			}{
				{"base delivery runs the helper on the base workdir", base,
					tt.deliverBin + " deliver '/data/workspace' '" + id + "'", true},
				{"the base session is never spawned on delivery", base, ensureSessionBin, false},
				{"delivery short-circuits on the receipt", base,
					`if [ -f "` + receiptPath(id) + `" ]; then exit 0; fi`, true},
				{"a per-chat session is spawned with the harness wrapper", named,
					"POSEIDON_WRAPPER=" + tt.wrapper + " POSEIDON_SESSION_KEY='chat-xyz' " + ensureSessionBin + " chat-xyz", true},
				{"per-chat delivery targets the chat's own workdir", named,
					tt.deliverBin + " deliver '/data/sessions/chat-xyz' '" + id + "'", true},
				{"the model override is written to the PVC", model,
					"printf '%s' '" + tt.model + "' > '/data/sessions/chat-xyz'/.poseidon-model", true},
				{"a model change respawns the harness wrapper", model,
					"tmux respawn-pane -k -t =chat-xyz: -c '/data/sessions/chat-xyz' 'POSEIDON_SESSION_KEY='\\''chat-xyz'\\'' " +
						tt.wrapper + " '\\''/data/sessions/chat-xyz'\\'''", true},
				// Unquoted words are tmux key names, so the command must be sent literal.
				{"compaction types the literal command", compact, "tmux send-keys -t =" + tt.pane + ": -l '/compact'", true},
				{"compaction tolerates an absent session", compact, "|| true", true},
				{"a retry is not marked final", base, tt.deliverBin + " deliver '/data/workspace' '" + id + "' ''", true},
				{"the last attempt is marked final", last, tt.deliverBin + " deliver '/data/workspace' '" + id + "' 'final'", true},
				{"a dead pane is revived with the wrapper", base, "tmux respawn-pane -k -t =agent: -c '/data/workspace' '" + tt.wrapper + "'", true},
				{"the fork runs before the session spawns", staged, "proto-fork '/data/workspace' 't:1'", true},
				{"only a fork runs the fork", named, "proto-fork", false},
			} {
				if strings.Contains(c.script, c.substr) != c.want {
					t.Errorf("%s: contains %q = %v, want %v:\n%s", c.what, c.substr, !c.want, c.want, c.script)
				}
			}
		})
	}
}

// An unknown or empty name is an error, never a fall back to some harness: a vessel must not
// run someone else's agent on its conversation.
func TestFor(t *testing.T) {
	if h, err := For(testProtocol.Name()); err != nil || h.Name() != testProtocol.Name() {
		t.Errorf("For(%q) = (%v, %v)", testProtocol.Name(), h, err)
	}
	for _, name := range []string{"", "nonesuch"} {
		if _, err := For(name); err == nil {
			t.Errorf("For(%q) must be an error", name)
		}
	}
}

// Validate must actually fail on an incomplete declaration — otherwise the check
// above passes for the wrong reason.
func TestValidateRejectsAnUnintegrableHarness(t *testing.T) {
	full := map[Capability]Support{}
	for _, c := range All() {
		full[c] = Native
	}
	if err := Validate(stub{caps: full}); err != nil {
		t.Fatalf("a fully-native harness must validate: %v", err)
	}

	missing := map[Capability]Support{}
	for _, c := range All() {
		if c != Transcript {
			missing[c] = Native
		}
	}
	if err := Validate(stub{caps: missing}); err != nil {
		t.Errorf("an undeclared optional capability is unsupported, not an error: %v", err)
	}
	delete(missing, Ask)
	if err := Validate(stub{caps: missing}); err == nil {
		t.Error("an undeclared mandatory capability must be an error")
	}

	// Transcript may be unsupported; Ask may not, because
	// a human gate that cannot survive the pod being deleted is not a gate.
	optional := map[Capability]Support{}
	for _, c := range All() {
		optional[c] = Native
	}
	optional[Transcript] = Unsupported
	if err := Validate(stub{caps: optional}); err != nil {
		t.Errorf("transcript is optional: %v", err)
	}
	for _, c := range mandatory {
		caps := map[Capability]Support{}
		for _, k := range All() {
			caps[k] = Native
		}
		caps[c] = Unsupported
		if err := Validate(stub{caps: caps}); err == nil {
			t.Errorf("%q is mandatory and must not validate as unsupported", c)
		}
	}
	badSup := map[Capability]Support{}
	for _, k := range All() {
		badSup[k] = Native
	}
	badSup[Confirm] = ""
	if err := Validate(stub{caps: badSup}); err == nil {
		t.Error("empty support value must fail Validate")
	}
	if err := Validate(stub{name: " ", caps: full}); err == nil {
		t.Error("empty harness name must fail Validate")
	}
	if err := Validate(stub{caps: full, mode: "unknown"}); err == nil {
		t.Error("unknown delivery mode must fail Validate")
	}
}

// stub is a harness that exists only to exercise Validate.
type stub struct {
	name string
	mode DeliveryMode
	caps map[Capability]Support
}

func (s stub) Name() string {
	if s.name != "" {
		return s.name
	}
	return "stub"
}
func (s stub) Capabilities() map[Capability]Support { return s.caps }
func (s stub) DeliveryMode() DeliveryMode {
	if s.mode != "" {
		return s.mode
	}
	return ModePane
}
func (stub) Session(key string) Session             { return Session{Key: key, Name: key} }
func (stub) ReadyScript() string                    { return "true" }
func (stub) DeliverScript(Delivery) string          { return "true" }
func (stub) ConfirmScript(string) string            { return "true" }
func (stub) Guard(script, _ string) string          { return script }
func (stub) InterruptScript(Session) string         { return "true" }
func (stub) ApproveScript(Session) string           { return "true" }
func (stub) SelectOptionScript(Session, int) string { return "true" }
func (stub) CompactScript(Session) string           { return "true" }
func (stub) KillScript(Session) string              { return "true" }

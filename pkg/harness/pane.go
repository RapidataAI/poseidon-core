package harness

import (
	"maps"
	"slices"
)

func wrapperLaunch(wrapper string, s Session) string {
	if s.Base {
		return wrapper
	}
	return "POSEIDON_SESSION_KEY=" + shQuote(s.Key) + " " + wrapper + " " + shQuote(s.Workdir)
}

// PaneSpec describes a harness the operator drives by keystrokes into its tmux pane.
type PaneSpec struct {
	Name string
	Caps map[Capability]Support
	// Wrapper launches the agent: no args for the base pane, the workdir for a chat's.
	Wrapper string
	// ModelDefault is the shell expression the wrapper's model resolves to with no .poseidon-model file.
	ModelDefault string
	// AgentRe is an extended regex matching the pane once the TUI takes input.
	AgentRe string
	// Composer is a shell filter reducing a pane capture to the composer's text.
	Composer string
	// Chips are the whitespace-free words a collapsed paste shows in the composer.
	Chips []string
	// ClearKey is sent once to clear the composer (empty skips it); KillKeys then repeat until it is clear.
	ClearKey, KillKeys string
	// NoEffort drops effort changes: the harness has no effort setting.
	NoEffort bool
	// PreInject runs before each paste.
	PreInject string
	// Gate is a dialog the TUI may show before it takes input (nil: none); delivery answers it.
	Gate *PaneGate
	// Approve answers the plan dialog (nil: no plan dialog); Interrupt stops a turn (nil: Escape).
	Approve, Interrupt func(Session) string
	// Env is added to the agent container's env (nil: none).
	Env func(model string) []EnvVar
	// UserOnlyEnv are env vars only the vessel owner's own secrets may set.
	UserOnlyEnv []string
	// Fork stages Delivery.ForkFrom/ForkAt for the wrapper's first launch of a new session (nil: no forks).
	Fork func(Delivery) string
	// Rewind records Delivery.RewindAt for the wrapper before core restarts the pane once per nonce (nil: no rewinds).
	Rewind func(Delivery) string
}

// PaneGate is a dialog whose selection cursor AgentRe would mistake for the composer: while Re matches the
// screen the pane is not ready, and delivery sends Keys, then Enter only once Chosen matches the screen.
type PaneGate struct {
	Re, Keys, Chosen string
}

// Forker is a harness that can start a session from another session's conversation (Delivery.ForkFrom).
type Forker interface{ Forks() bool }

// Rewinder is a harness that can restart a session cut back to an earlier record (Delivery.RewindAt).
type Rewinder interface{ Rewinds() bool }

// Pane builds a pane-driven harness from spec.
func Pane(spec PaneSpec) Harness { return paneHarness{spec: spec} }

type paneHarness struct {
	paneBase
	spec PaneSpec
}

func (p paneHarness) Name() string                         { return p.spec.Name }
func (p paneHarness) Capabilities() map[Capability]Support { return maps.Clone(p.spec.Caps) }
func (p paneHarness) DeliveryMode() DeliveryMode           { return ModePane }

func (p paneHarness) dialect() paneDialect {
	return paneDialect{name: p.spec.Name, agentRe: p.spec.AgentRe, composer: p.spec.Composer,
		chips: p.spec.Chips, clear: p.spec.ClearKey, kill: p.spec.KillKeys, gate: p.spec.Gate}
}

func (p paneHarness) InterruptScript(s Session) string {
	if p.spec.Interrupt != nil {
		return p.spec.Interrupt(s)
	}
	return p.paneBase.InterruptScript(s)
}

func (p paneHarness) ApproveScript(s Session) string {
	if p.spec.Approve != nil {
		return p.spec.Approve(s)
	}
	return "true"
}

func (p paneHarness) CompactScript(s Session) string {
	return "printf '%s' " + shQuote("/compact") + " | (\n" + paneInjectScript(s, p.dialect()) + "\n)\n"
}

func (p paneHarness) DeliverScript(d Delivery) string {
	if p.spec.NoEffort {
		d.HasEffort = false
	}
	return p.Guard(wrapperDeliverScript(d, p.spec, p.dialect()), d.ID)
}

func (p paneHarness) UserOnlyEnv() []string { return slices.Clone(p.spec.UserOnlyEnv) }

func (p paneHarness) Forks() bool   { return p.spec.Fork != nil }
func (p paneHarness) Rewinds() bool { return p.spec.Rewind != nil }

func (p paneHarness) PodEnv(model string) []EnvVar {
	if p.spec.Env == nil {
		return nil
	}
	return p.spec.Env(model)
}

// ProtocolSpec describes a harness whose own daemon takes the prompt; the pane only shows the turn.
type ProtocolSpec struct {
	Name         string
	Caps         map[Capability]Support
	Wrapper      string
	ModelDefault string
	// Deliver is the in-pod helper run as `<Deliver> deliver <workdir> <entry id> [final]`.
	Deliver string
	// Ready exits 0 once the daemon takes prompts.
	Ready string
	// Approve answers the plan dialog (nil: no plan dialog).
	Approve func(Session) string
	// Revive respawns a chat's pane whose wrapper exited before each delivery.
	Revive      bool
	Env         func(model string) []EnvVar
	UserOnlyEnv []string
	// Fork seeds a new session from Delivery.ForkFrom/ForkAt before its wrapper starts (nil: no forks).
	Fork func(Delivery) string
}

// Protocol builds a protocol-driven harness from spec.
func Protocol(spec ProtocolSpec) Harness { return protocolHarness{spec: spec} }

type protocolHarness struct {
	paneBase
	spec ProtocolSpec
}

func (p protocolHarness) Forks() bool                          { return p.spec.Fork != nil }
func (p protocolHarness) Name() string                         { return p.spec.Name }
func (p protocolHarness) Capabilities() map[Capability]Support { return maps.Clone(p.spec.Caps) }
func (p protocolHarness) DeliveryMode() DeliveryMode           { return ModeProtocol }
func (p protocolHarness) ReadyScript() string                  { return p.spec.Ready }
func (p protocolHarness) CompactScript(s Session) string       { return paneTypeCommandScript(s, "/compact") }

func (p protocolHarness) ApproveScript(s Session) string {
	if p.spec.Approve != nil {
		return p.spec.Approve(s)
	}
	return "true"
}

func (p protocolHarness) DeliverScript(d Delivery) string {
	respawn := func(d Delivery, s Session) string {
		return respawnScript(d, s, wrapperLaunch(p.spec.Wrapper, s), p.spec.ModelDefault)
	}
	var revive func(Session) string
	if p.spec.Revive {
		revive = func(s Session) string { return paneReviveScript(s, wrapperLaunch(p.spec.Wrapper, s)) }
	}
	var fork string
	if d.ForkFrom != "" && !d.Session.Base && p.spec.Fork != nil {
		fork = p.spec.Fork(d)
	}
	return protocolDeliverScript(d, p.spec.Wrapper, p.spec.Deliver, fork, respawn, revive)
}

func (p protocolHarness) UserOnlyEnv() []string { return slices.Clone(p.spec.UserOnlyEnv) }

func (p protocolHarness) PodEnv(model string) []EnvVar {
	if p.spec.Env == nil {
		return nil
	}
	return p.spec.Env(model)
}

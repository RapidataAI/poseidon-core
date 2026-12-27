// Package harness defines the boundary between Poseidon and the agent binary in a vessel's tmux pane.
// Every harness occupies a tmux pane (pane or protocol delivery) and answers durable confirmation separately.
package harness

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
)

// Capability is one of the capabilities Poseidon consumes from a harness (Deliver and Confirm are split).
type Capability string

const (
	Readiness  Capability = "readiness"
	Deliver    Capability = "deliver"
	Confirm    Capability = "confirm"
	Observe    Capability = "observe"
	Transcript Capability = "transcript"
	Resume     Capability = "resume"
	// Ask puts a question to a human and ends the turn so sleep/wake stays intact.
	Ask       Capability = "ask"
	Configure Capability = "configure"
)

// Support declares how a harness satisfies a capability.
type Support string

const (
	Native      Support = "native"
	Fallback    Support = "fallback"
	Unsupported Support = "unsupported"
)

// DeliveryMode is how the operator gets a prompt into a harness's session.
type DeliveryMode string

const (
	ModePane     DeliveryMode = "pane"
	ModeProtocol DeliveryMode = "protocol"
)

// mandatory capabilities cannot be Unsupported or undeclared; Deliver is omitted because pane delivery always exists.
// A capability added later is never mandatory, so a harness built before it still validates.
var mandatory = []Capability{Confirm, Resume, Ask, Configure}

// Session is one agent conversation inside a vessel pod (tmux session + per-session workdir).
type Session struct {
	Key     string
	Name    string
	Workdir string
	// Base marks the entrypoint's pre-spawned session; never spawned on demand or torn down.
	Base bool
}

// Delivery is one queue entry on its way into a session.
type Delivery struct {
	Session Session
	ID      string
	// Setup is Poseidon-owned in-pod setup (e.g. image fetches) spliced in before prompt submission.
	Setup string
	// Model/HasModel distinguish explicit reset ("") from no override recorded.
	Model     string
	HasModel  bool
	Effort    string
	HasEffort bool
	ForkFrom  string
	ForkAt    string
	// RewindNonce restarts the agent from RewindAt once per nonce before this prompt lands.
	RewindNonce string
	RewindAt    string
	// LastAttempt marks the final retry so protocol harnesses withdraw queued state on failure.
	LastAttempt bool
}

// DiagPrefix marks the stderr key=value line an in-pod delivery script writes on failure (`reason` required).
const DiagPrefix = "poseidon-delivery-diag"

// Harness is the operator-facing contract for an agent binary in a vessel pod.
// Frozen: new behaviour comes as optional interfaces detected by type assertion (PodEnver, UserOnlyEnver).
type Harness interface {
	Name() string
	Capabilities() map[Capability]Support
	DeliveryMode() DeliveryMode
	Session(key string) Session
	// ReadyScript exits 0 once the pod's sessions can be driven.
	ReadyScript() string
	// DeliverScript delivers stdin end to end, guarded by entry ID, writing the durable receipt only on confirmation.
	DeliverScript(d Delivery) string
	// ConfirmScript exits 0 iff queue entry id entered the conversation (durable across pod loss); "" if unconfirmable.
	ConfirmScript(id string) string
	// Guard runs script at most once per id with a durable receipt; exits ReceiptUnwritableExit if receipt write fails.
	Guard(script, id string) string
	InterruptScript(s Session) string
	ApproveScript(s Session) string
	SelectOptionScript(s Session, index int) string
	CompactScript(s Session) string
	KillScript(s Session) string
}

// EnvVar is one variable a harness adds to its agent container's env.
type EnvVar struct{ Name, Value string }

// PodEnver is a harness that needs env on the agent container itself, so pod-execs see it too.
type PodEnver interface {
	PodEnv(model string) []EnvVar
}

// UserOnlyEnver is a harness whose personal credentials ride env vars only a person's own secrets may set:
// the operator masks them on every vessel whose org env could otherwise carry one.
type UserOnlyEnver interface {
	UserOnlyEnv() []string
}

var installed atomic.Pointer[map[string]Harness]

// Install freezes the harnesses this process drives. It runs once, before the operator's manager starts.
func Install(hs ...Harness) error {
	set := make(map[string]Harness, len(hs))
	for _, h := range hs {
		if err := Validate(h); err != nil {
			return err
		}
		if set[h.Name()] != nil {
			return fmt.Errorf("harness %q is installed twice", h.Name())
		}
		set[h.Name()] = h
	}
	if !installed.CompareAndSwap(nil, &set) {
		return errors.New("harnesses are already installed")
	}
	return nil
}

// For resolves an installed harness by name; an empty name is an unknown harness like any other.
func For(name string) (Harness, error) {
	if set := installed.Load(); set != nil {
		if h, ok := (*set)[name]; ok {
			return h, nil
		}
	}
	return nil, fmt.Errorf("unknown harness %q", name)
}

// UserOnlyEnv lists every installed harness's user-only env vars, sorted.
func UserOnlyEnv() []string {
	var out []string
	if set := installed.Load(); set != nil {
		for _, h := range *set {
			if u, ok := h.(UserOnlyEnver); ok {
				out = append(out, u.UserOnlyEnv()...)
			}
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// Validate checks that h declares a valid name, delivery mode, a valid support level for each capability
// it declares, and every mandatory capability as supported; an undeclared one is Unsupported.
func Validate(h Harness) error {
	if strings.TrimSpace(h.Name()) == "" {
		return fmt.Errorf("harness has an empty name")
	}
	switch h.DeliveryMode() {
	case ModePane, ModeProtocol:
	default:
		return fmt.Errorf("harness %q declares invalid delivery mode %q", h.Name(), h.DeliveryMode())
	}
	for c, sup := range h.Capabilities() {
		switch sup {
		case Native, Fallback, Unsupported:
		default:
			return fmt.Errorf("harness %q declares invalid support %q for capability %q", h.Name(), sup, c)
		}
	}
	for _, c := range mandatory {
		if SupportOf(h, c) == Unsupported {
			return fmt.Errorf("harness %q does not support mandatory capability %q", h.Name(), c)
		}
	}
	return nil
}

// SupportOf is how h supports c; a capability it does not declare is Unsupported.
func SupportOf(h Harness, c Capability) Support {
	if sup, ok := h.Capabilities()[c]; ok {
		return sup
	}
	return Unsupported
}

// All returns all capabilities in canonical order.
func All() []Capability {
	return []Capability{Readiness, Deliver, Confirm, Observe, Transcript, Resume, Ask, Configure}
}

// protocolDeliverScript builds the guarded in-pod delivery script shared by protocol harnesses.
func protocolDeliverScript(
	d Delivery, wrapperBin, deliverBin, fork string,
	respawn func(Delivery, Session) string, revive func(Session) string,
) string {
	s := d.Session
	var b strings.Builder
	b.WriteString("set -e\n")
	if d.HasModel {
		b.WriteString(modelWriteScript(s.Workdir, d.Model))
	}
	if d.HasEffort {
		b.WriteString(effortWriteScript(s.Workdir, d.Effort))
	}
	b.WriteString(fork)
	if !s.Base {
		b.WriteString("POSEIDON_WRAPPER=" + wrapperBin + " " +
			ensureSessionScript(s) + "\n")
	}
	b.WriteString(respawn(d, s))
	if revive != nil {
		b.WriteString(revive(s))
	}
	b.WriteString(d.Setup)
	b.WriteString(deliverBin + " deliver " + shQuote(s.Workdir) + " " + shQuote(d.ID) +
		" " + shQuote(finalArg(d.LastAttempt)) + "\n")
	return guard(b.String(), d.ID)
}

// finalArg returns "final" on the last retry attempt so the deliver helper withdraws queued state on failure.
func finalArg(last bool) string {
	if last {
		return "final"
	}
	return ""
}

// paneTypeCommandScript types a literal composer command (-l prevents key-name parsing) and submits it.
func paneTypeCommandScript(s Session, cmd string) string {
	t := PaneTarget(s.Name)
	return "tmux send-keys -t " + t + " -l " + shQuote(cmd) + " 2>/dev/null; sleep 0.4; " +
		"tmux send-keys -t " + t + " Enter 2>/dev/null || true"
}

// paneReviveScript respawns a session pane only when its wrapper wrote an exit marker.
func paneReviveScript(s Session, launch string) string {
	return "poseidon_exit_mark=" + agentExitedMark(s.Workdir) + "\n" +
		"if [ -f \"$poseidon_exit_mark\" ] && tmux has-session -t " + SessionTarget(s.Name) + " 2>/dev/null; then\n" +
		"  echo 'poseidon: " + s.Name + " pane has no live agent; relaunching' >&2\n" +
		"  tmux respawn-pane -k -t " + PaneTarget(s.Name) +
		" -c " + shQuote(s.Workdir) + " " + shQuote(launch) + " || true\n" +
		"fi\n"
}

// AgentExitedDir holds container-local (/tmp, never PVC or workspace) exit markers written by harness wrappers.
const AgentExitedDir = "/tmp/poseidon-agent-exited"

// agentExitedMark returns the per-workdir marker path hashed to match the wrapper scripts.
func agentExitedMark(workdir string) string {
	return "\"" + AgentExitedDir + "/$(printf '%s' " + shQuote(workdir) + " | md5sum | cut -d' ' -f1)\""
}

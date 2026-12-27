package harness

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strconv"
	"strings"
)

// BaseSession is the entrypoint's tmux session, the same for every harness: ttyd attaches to that literal.
const BaseSession = "agent"

const ensureSessionBin = "poseidon-ensure-session.sh"

// paneSession resolves a routing key to its tmux session and workdir, sanitizing tmux selector chars ('.', ':').
func paneSession(key string) Session {
	name := BaseSession
	if key != "" {
		name = strings.Map(func(r rune) rune {
			switch {
			case r == '.' || r == ':':
				return '-'
			case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '-', r == '_':
				return r
			}
			return -1
		}, key)
		name = strings.TrimLeft(name, "-")
	}
	if name == "" || name == BaseSession {
		return Session{Key: key, Name: BaseSession, Workdir: "/data/workspace", Base: true}
	}
	return Session{Key: key, Name: name, Workdir: "/data/sessions/" + name}
}

// SessionTarget is a tmux target matching session name exactly.
func SessionTarget(name string) string { return "=" + name }

// PaneTarget is a tmux target for the active pane of session name, matched exactly.
func PaneTarget(name string) string { return "=" + name + ":" }

// ValidateSessionKey rejects non-empty routing keys whose sanitized tmux name would collide
// with another key or fold back onto the base session.
func ValidateSessionKey(key string) error {
	if key == "" {
		return nil
	}
	s := paneSession(key)
	if s.Base || s.Name != key {
		return fmt.Errorf("session key %q is ambiguous or collides with base session %q", key, BaseSession)
	}
	return nil
}

// paneBase supplies the session, receipt and tmux defaults every built harness shares.
type paneBase struct{}

func (paneBase) Session(key string) Session { return paneSession(key) }

func (paneBase) ReadyScript() string { return "tmux has-session -t " + SessionTarget(BaseSession) }

// receiptPath returns the PVC-durable delivery receipt path for id ("" if id is empty).
// When sanitizing alters id, a short hash of the raw id is appended to avoid collisions.
func receiptPath(id string) string {
	if id == "" {
		return ""
	}
	cleaned := strings.Map(func(r rune) rune {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '-':
			return r
		}
		return -1
	}, id)
	if cleaned == "" {
		return ""
	}
	if cleaned != id {
		sum := sha256.Sum256([]byte(id))
		cleaned += "-" + hex.EncodeToString(sum[:6])
	}
	return "${DATA_DIR:-/data}/.poseidon/delivered/" + cleaned
}

// ReceiptUnwritableExit signals the guarded action succeeded but its PVC receipt failed (e.g. disk full).
// Must never be retried: the caller dequeues the entry instead of double-delivering.
const ReceiptUnwritableExit = 9

func (paneBase) Guard(script, id string) string { return guard(script, id) }

// guard makes script idempotent per id via a PVC receipt written only after success.
func guard(script, id string) string {
	receipt := receiptPath(id)
	if receipt == "" {
		return script
	}
	return `if [ -f "` + receipt + `" ]; then exit 0; fi` + "\n" +
		"(\n" + script + "\n)\n" +
		"poseidon_rc=$?\n" +
		`if [ "$poseidon_rc" -ne 0 ]; then exit "$poseidon_rc"; fi` + "\n" +
		`if ! { mkdir -p "$(dirname "` + receipt + `")" && touch "` + receipt + `"; }; then` + "\n" +
		`  echo 'poseidon: action confirmed but its receipt could not be written (disk full?)' >&2` + "\n" +
		`  exit ` + strconv.Itoa(ReceiptUnwritableExit) + "\n" +
		`fi`
}

func (paneBase) ConfirmScript(id string) string {
	receipt := receiptPath(id)
	if receipt == "" {
		return ""
	}
	return `test -f "` + receipt + `"`
}

func (paneBase) InterruptScript(s Session) string {
	return "tmux send-keys -t " + PaneTarget(s.Name) + " Escape 2>/dev/null || true"
}

// KeysScript presses keys into the session's pane one after another, tolerating an absent session.
func KeysScript(s Session, keys ...string) string {
	t := PaneTarget(s.Name)
	parts := make([]string, len(keys))
	for i, k := range keys {
		parts[i] = "tmux send-keys -t " + t + " " + k + " 2>/dev/null"
	}
	return strings.Join(parts, "; sleep 0.4; ") + " || true"
}

// SelectOptionScript uses Down+Enter because consent dialogs use a caret with no option numbers.
func (paneBase) SelectOptionScript(s Session, index int) string {
	t := PaneTarget(s.Name)
	var b strings.Builder
	for range index {
		b.WriteString("tmux send-keys -t " + t + " Down 2>/dev/null; sleep 0.2; ")
	}
	b.WriteString("sleep 0.4; tmux send-keys -t " + t + " Enter 2>/dev/null || true")
	return b.String()
}

func (paneBase) KillScript(s Session) string {
	return "tmux kill-session -t " + SessionTarget(s.Name) + " 2>/dev/null || true"
}

// ShQuote single-quotes s for a POSIX shell.
func ShQuote(s string) string { return shQuote(s) }

func shQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// ensureSessionScript passes the raw routing key in POSEIDON_SESSION_KEY so hooks match dashboard routing.
func ensureSessionScript(s Session) string {
	return "POSEIDON_SESSION_KEY=" + shQuote(s.Key) + " " + ensureSessionBin + " " + s.Name
}

// launchRespawnScript restarts an idle pane whose secrets/MCP/OAuth changed since launch;
// idle requires a Stop stamped after the last submit (afterConfig skips if already respawned).
func launchRespawnScript(s Session, launch string, afterConfig bool) string {
	h := "$(printf '%s' " + shQuote(s.Workdir) + " | md5sum | cut -d' ' -f1)"
	markKey := s.Key
	if s.Base {
		markKey = ""
	}
	guard := ""
	if afterConfig {
		guard = "[ -z \"${poseidon_relaunch:-}\" ] && "
	}
	return "poseidon_h=" + h + "\n" +
		"if " + guard + "command -v poseidon-launch-mark >/dev/null 2>&1 && " +
		"[ -f \"" + launchedDir + "/$poseidon_h\" ] && " +
		"[ \"$(cat \"" + stoppedDir + "/$poseidon_h\" 2>/dev/null || echo 0)\" -gt " +
		"\"$(cat \"" + submitsDir + "/$poseidon_h\" 2>/dev/null || echo 0)\" ] && " +
		"[ \"$(cat \"" + launchedDir + "/$poseidon_h\")\" != " +
		"\"$(POSEIDON_SESSION_KEY=" + shQuote(markKey) + " poseidon-launch-mark)\" ] && " +
		"tmux has-session -t " + SessionTarget(s.Name) + " 2>/dev/null; then\n" +
		"  tmux respawn-pane -k -t " + PaneTarget(s.Name) +
		" -c " + shQuote(s.Workdir) + " " + shQuote(launch) + " || true\n" +
		"fi\n"
}

// LaunchedDir, StoppedDir and SubmitsDir hold, per session workdir, the launch mark its wrapper
// recorded, its last Stop (poseidon-env-hook.sh) and its last submitted prompt (poseidon-event turn.started).
const (
	LaunchedDir = "/run/poseidon/launched"
	StoppedDir  = "/tmp/poseidon-stopped"
	SubmitsDir  = "/tmp/poseidon-submits"
)

// launchedDir, stoppedDir and submitsDir are what the scripts use; tests point them at a temp dir.
var launchedDir, stoppedDir, submitsDir = LaunchedDir, StoppedDir, SubmitsDir

// modelWriteScript writes .poseidon-model (or removes it on "" to reset to launch default).
func modelWriteScript(workdir, model string) string {
	wd := shQuote(workdir)
	b := "mkdir -p " + wd + "\n"
	if model == "" {
		return b + "rm -f " + wd + "/.poseidon-model\n"
	}
	return b + "printf '%s' " + shQuote(model) + " > " + wd + "/.poseidon-model\n"
}

// rewindScript restarts the pane once per nonce, after prep records where the wrapper cuts the conversation.
func rewindScript(s Session, nonce, prep, launch string) string {
	wd := shQuote(s.Workdir)
	return "if [ \"$(cat " + wd + "/.poseidon-rewind-done 2>/dev/null)\" != " + shQuote(nonce) + " ]; then\n" +
		prep +
		"tmux respawn-pane -k -t " + PaneTarget(s.Name) + " -c " + wd + " " + shQuote(launch) + "\n" +
		"printf '%s' " + shQuote(nonce) + " > " + wd + "/.poseidon-rewind-done\nfi\n"
}

// effortWriteScript writes .poseidon-effort even when "" (present-and-empty = no --effort flag; absent = no override).
func effortWriteScript(workdir, effort string) string {
	wd := shQuote(workdir)
	return "mkdir -p " + wd + "\n" +
		"printf '%s' " + shQuote(effort) + " > " + wd + "/.poseidon-effort\n"
}

// respawnScript relaunches an already-running pane once if model or effort diverged from its launch markers.
func respawnScript(d Delivery, s Session, launch, modelDefault string) string {
	if !d.HasModel && !d.HasEffort {
		return ""
	}
	wd := shQuote(s.Workdir)
	b := "poseidon_relaunch=\n"
	if d.HasModel {
		// Check existence (-f), not -n: "" is a valid reset back to default model.
		b += "poseidon_want=\"$(cat " + wd + "/.poseidon-model 2>/dev/null || " +
			"printf '%s' \"" + modelDefault + "\")\"\n" +
			"poseidon_active=\"$(cat " + wd + "/.poseidon-model-active 2>/dev/null || true)\"\n" +
			"if [ -f " + wd + "/.poseidon-model-active ] && " +
			"[ \"$poseidon_want\" != \"$poseidon_active\" ]; then poseidon_relaunch=1; fi\n"
	}
	if d.HasEffort {
		// Check existence (-f), not -n: "" is a valid reset back to default effort.
		b += "poseidon_active_effort=\"$(cat " + wd + "/.poseidon-effort-active 2>/dev/null || true)\"\n" +
			"if [ -f " + wd + "/.poseidon-effort-active ] && " +
			"[ " + shQuote(d.Effort) + " != \"$poseidon_active_effort\" ]; then poseidon_relaunch=1; fi\n"
	}
	return b + "if [ -n \"$poseidon_relaunch\" ]; then tmux respawn-pane -k -t " +
		PaneTarget(s.Name) + " -c " + wd + " " + shQuote(launch) + "; fi\n"
}

// SqueezeFilter strips ASCII whitespace in C locale so wrapped tokens match across capture-pane rows.
const SqueezeFilter = `LC_ALL=C tr -d '[:space:]'`

// ComposerFilter extracts the last "❯" composer block up to its closing divider (ignoring transcript history).
const ComposerFilter = `awk 'index($0,"❯"){seen=1; buf=""} seen && /^─/{seen=0} seen{buf=buf $0} END{print buf}'` +
	" | " + SqueezeFilter

// ComposerScrollback reads into scrollback so a tall composer's "❯" anchor never scrolls out of capture.
const ComposerScrollback = 200

// paneDialect configures paneInjectScript for one TUI (agent-pane regex, composer filter, paste chip,
// and clear/kill keys; empty clear skips the initial clear).
type paneDialect struct {
	name     string
	agentRe  string
	composer string
	chips    []string
	clear    string
	kill     string
	gate     *PaneGate
}

// wrapperDeliverScript is the pane delivery of a harness whose wrapper reads the model and effort files
// and resumes the workdir's conversation itself, so a change to either is a respawn of that wrapper.
func wrapperDeliverScript(d Delivery, spec PaneSpec, dialect paneDialect) string {
	s := d.Session
	launch := wrapperLaunch(spec.Wrapper, s)
	var b strings.Builder
	b.WriteString("set -e\n")
	// Write model/effort before spawning a lazy session so it launches straight onto them.
	if d.HasModel {
		b.WriteString(modelWriteScript(s.Workdir, d.Model))
	}
	if d.HasEffort {
		b.WriteString(effortWriteScript(s.Workdir, d.Effort))
	}
	if d.ForkFrom != "" && !s.Base && spec.Fork != nil {
		b.WriteString(spec.Fork(d))
	}
	if !s.Base {
		b.WriteString("POSEIDON_WRAPPER=" + spec.Wrapper + " " + ensureSessionScript(s) + "\n")
	}
	if d.RewindNonce != "" && spec.Rewind != nil {
		b.WriteString(rewindScript(s, d.RewindNonce, spec.Rewind(d), launch))
	}
	b.WriteString(respawnScript(d, s, launch, spec.ModelDefault))
	b.WriteString(paneReviveScript(s, launch))
	b.WriteString(launchRespawnScript(s, launch, d.HasModel || d.HasEffort))
	b.WriteString(d.Setup)
	b.WriteString(spec.PreInject)
	b.WriteString(paneInjectScript(s, dialect))
	return b.String()
}

// paneInjectScript pastes stdin into the pane in the harness dialect, exiting non-zero unless submission is confirmed.
// Invariants:
//   - An unlocatable composer is distinct from a proven-absent prompt (never re-paste when unlocatable).
//   - Absent-from-composer submission fallback requires stage 1 to have confirmed the paste landed.
//   - Enter is withheld if the pane no longer matches agent_pane (never submit into a bare shell).
//   - Pre-paste clear requires holds_prompt (keeps human drafts); the fallback sends kill keys, never a second clear.
//   - SUBMIT_MARK hashes s.Workdir identically to poseidon-event turn.started.
func paneInjectScript(s Session, d paneDialect) string {
	target := PaneTarget(s.Name)
	capture := "tmux capture-pane -pJt " + target + " -S -" + strconv.Itoa(ComposerScrollback)
	clearOnce := ""
	if d.clear != "" {
		clearOnce = "  tmux send-keys -t " + target + " " + d.clear + "\n  sleep 0.6\n  absent_from_composer && return 0\n"
	}
	var chips strings.Builder
	for _, c := range d.chips {
		chips.WriteString("  printf '%s\\n' \"$1\" | grep -qF -- " + shQuote(c) + " && return 0\n")
	}
	gateOpen, answerGate := "false", ":"
	if g := d.gate; g != nil {
		gateOpen = "tmux capture-pane -pt " + target + " 2>/dev/null | grep -qE " + shQuote(g.Re)
		answerGate = "tmux send-keys -t " + target + " " + g.Keys + "; sleep 0.3; " +
			"if tmux capture-pane -pt " + target + " 2>/dev/null | grep -qE " + shQuote(g.Chosen) + "; then " +
			"tmux send-keys -t " + target + " Enter; fi"
	}
	return `(
PROMPT_TMP=$(mktemp /tmp/poseidon-inject.XXXXXX)
trap 'rm -f "$PROMPT_TMP"' EXIT
cat > "$PROMPT_TMP"
EXIT_MARK=` + agentExitedMark(s.Workdir) + `
gate_open() { ` + gateOpen + `; }
answer_gate() { ` + answerGate + `; }
# A wrapper whose agent exited leaves a bare shell under the TUI's last screen: pasting there runs the prompt.
agent_pane() {
  [ ! -f "$EXIT_MARK" ] || return 1
  gate_open && return 1
  tmux capture-pane -pt ` + target + ` 2>/dev/null | grep -qE ` + shQuote(d.agentRe) + `
}
composer() { ` + capture + ` 2>/dev/null | ` + d.composer + `; }
holds_prompt() {
` + chips.String() + `  [ -n "$FP" ] && printf '%s\n' "$1" | grep -qF -- "$FP"
}
# Positive evidence that our prompt is NOT in the composer: the block was
# located and does not hold it. An unlocatable composer is not this.
absent_from_composer() {
  cur="$(composer)"
  [ -n "$cur" ] && ! holds_prompt "$cur"
}
submit_confirmed() {
  [ -f "$SUBMIT_MARK" ] || return 1
  if [ -f "${SUBMIT_MARK}.prompt" ]; then
    [ "$(cat "${SUBMIT_MARK}.prompt" 2>/dev/null)" = "$PROMPT_HASH" ]
    return $?
  fi
  return 0
}
pasted=0
clear_composer() {
  if [ "$pasted" = 0 ]; then
    holds_prompt "$(composer)" || return 0
  else
    absent_from_composer && return 0
  fi
` + clearOnce + `  prev=''
  for _ in $(seq 1 24); do
    tmux send-keys -t ` + target + ` ` + d.kill + `
    sleep 0.2
    cur="$(composer)"
    absent_from_composer && break
    [ "$cur" = "$prev" ] && break
    prev="$cur"
  done
}
FP=$(head -n1 "$PROMPT_TMP" | LC_ALL=C grep -oE '^[ -~]{1,32}' | ` + SqueezeFilter + ` || true)
PROMPT_HASH=$({ ` + SqueezeFilter + ` < "$PROMPT_TMP"; } | sha256sum | cut -d' ' -f1)
SUBMIT_MARK="/tmp/poseidon-submits/$(printf '%s' ` + shQuote(s.Workdir) + ` | md5sum | cut -d' ' -f1)"
delivered=0
pastes=0
stage=none
ready=0
for _ in $(seq 1 40); do
  if gate_open; then answer_gate; fi
  if agent_pane; then ready=1; break; fi
  sleep 0.5
done
if [ "$ready" != 1 ]; then
  stage=pane-not-agent
else
  rm -f "$SUBMIT_MARK" "${SUBMIT_MARK}.prompt"
  tmux load-buffer -b poseidon-inject "$PROMPT_TMP"
  for _ in $(seq 1 4); do
    clear_composer
    if ! agent_pane; then stage=pane-not-agent; break; fi
    tmux paste-buffer -p -b poseidon-inject -t ` + target + `
    pasted=1
    pastes=$((pastes+1))
    landed=0
    for _ in $(seq 1 12); do
      if holds_prompt "$(composer)"; then landed=1; break; fi
      sleep 0.5
    done
    [ "$landed" = 1 ] || stage=paste-not-landed
    if ! agent_pane; then stage=pane-not-agent; break; fi
    [ "$landed" = 1 ] && stage=submit-not-confirmed
    for _ in $(seq 1 8); do
      if ! agent_pane; then stage=pane-not-agent; break; fi
      tmux send-keys -t ` + target + ` Enter
      sleep 0.6
      if submit_confirmed; then delivered=1; break; fi
      if [ "$landed" = 1 ] && absent_from_composer; then
        delivered=1
        break
      fi
      if [ -f "$SUBMIT_MARK" ] && [ -f "${SUBMIT_MARK}.prompt" ]; then stage=submit-unattributed; break; fi
    done
    [ "$delivered" = 1 ] && break
    if [ "$stage" = pane-not-agent ] || [ "$stage" = submit-unattributed ]; then break; fi
    absent_from_composer || break
  done
  tmux delete-buffer -b poseidon-inject 2>/dev/null || true
fi
if [ "$delivered" != 1 ]; then
  if [ "$pasted" = 1 ]; then clear_composer; fi
  echo 'poseidon: delivery not confirmed; leaving prompt queued for retry' >&2
  PANE=$(tmux display-message -p -t ` + target + ` '#{pane_current_command}' 2>/dev/null || true)
  printf '` + DiagPrefix + ` reason=%s harness=` + d.name +
		` pane=%s pastes=%s fingerprint=%s submit_mark=%s gate=%s exited=%s composer=%s\n' \
    "$stage" "${PANE:-unknown}" "$pastes" \
    "$([ -n "$FP" ] && echo yes || echo no)" \
    "$([ -f "$SUBMIT_MARK" ] && echo yes || echo no)" \
    "$(gate_open && echo open || echo no)" "$([ -f "$EXIT_MARK" ] && echo yes || echo no)" \
    "$([ -n "$(composer)" ] && echo located || echo unlocatable)" >&2
  exit 7
fi
)`
}

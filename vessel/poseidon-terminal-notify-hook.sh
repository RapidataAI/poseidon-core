#!/usr/bin/env bash
# Desktop notification on the attached terminal (OSC 777 + BEL, wrapped for tmux passthrough) when a turn ends or
# the agent needs the person. Best-effort: exits 0 without a tty; POSEIDON_TERMINAL_NOTIFY=0 opts out.
set -uo pipefail

case "${POSEIDON_TERMINAL_NOTIFY:-1}" in
  0|false|no|off) exit 0 ;;
esac
# The owner's pinned "Terminal notifications" setting, written by poseidon-init.
grep -qsx 'notifyTerminal=false' "${DATA_DIR:-/data}/.poseidon/user-settings" && exit 0

# No controlling terminal → nothing to notify.
[[ -w /dev/tty ]] || exit 0

# The canonical event on stdin (docs/design/harness-contract.md): turn.ended, turn.failed or turn.waiting.
payload="$(cat)"
event="" kind="" message=""
if command -v jq >/dev/null 2>&1; then
  event="$(printf '%s' "$payload"   | jq -r '.event // ""' 2>/dev/null)"
  kind="$(printf '%s' "$payload"    | jq -r '.kind // ""'  2>/dev/null)"
  message="$(printf '%s' "$payload" | jq -r '[.text, .detail, .error] | map(strings | select(. != "")) | first // ""' 2>/dev/null)"
fi

vessel="${POSEIDON_VESSEL_NAME:-$HOSTNAME}"
title="⚓ Poseidon"
case "$event" in
  turn.ended)
    body="${vessel} — finished, ready for you" ;;
  turn.failed)
    body="${vessel} — the turn failed: ${message:-see the session}" ;;
  *)
    title="⚓ Poseidon — needs you"
    case "$kind" in
      plan) body="${vessel} — plan ready for your review" ;;
      *) body="${message:-The agent is waiting on your input} (${vessel})" ;;
    esac ;;
esac

# OSC 777 forbids ';' (field delimiter), BEL (terminator) and newlines in the
# title/body; collapse them so a question containing any can't truncate or
# corrupt the sequence. Cap the body so a long question stays a tidy banner.
# Every other control byte goes too: an ESC from agent text could close the sequence and start another.
sanitize() { printf '%s' "$1" | tr '\n\r' '  ' | tr ';' ',' | LC_ALL=C tr -d '\000-\037\177'; }
title="$(sanitize "$title")"
body="$(sanitize "$body")"
[[ ${#body} -gt 140 ]] && body="${body:0:137}..."

ESC=$'\033' BEL=$'\007'
osc="${ESC}]777;notify;${title};${body}${BEL}"
if [[ -n "${TMUX:-}" ]]; then
  # tmux DCS passthrough: double every ESC inside the payload, then envelope.
  osc="${ESC}Ptmux;${osc//$ESC/$ESC$ESC}${ESC}\\"
fi

# Banner first, then BEL for the audible/dock cue. Failure to reach the tty
# (race on detach) must not surface — the agent keeps going regardless.
{ printf '%s' "$osc"; printf '%s' "$BEL"; } > /dev/tty 2>/dev/null || true

exit 0

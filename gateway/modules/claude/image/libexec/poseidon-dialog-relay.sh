#!/usr/bin/env bash
# Poseidon blocking-dialog relay (Claude Code Notification hook). A modal dialog
# the harness opens in the pane — the usage-credits consent gate, the bypass-
# permissions warning — stops the turn dead, and the chat UI cannot see the pane,
# so the session reads as THINKING forever. This captures the dialog, POSTs it to
# the gateway as an answerable question (POST /agent/question, dialog:true), and
# the user's click comes back as a selection in the pane (QueuedPrompt.SelectOption).
#
# A relayed tool-permission prompt leaves a marker; poseidon-prompt-watchdog.sh then waits for
# the dashboard answer instead of denying after its short grace.
set -uo pipefail

SESSION="${POSEIDON_TMUX_SESSION:-agent}"
LOG="${POSEIDON_DIALOG_RELAY_LOG:-/data/.poseidon-dialog-relay.log}"
RELAYED="${POSEIDON_PERMISSION_RELAYED_MARKER:-/tmp/.poseidon-permission-relayed.${SESSION}}"

log() { printf '%s %s\n' "$(date -Is)" "$*" >>"$LOG" 2>/dev/null || true; }

payload="$(cat)"
[[ "$(jq -r '.notification_type // empty' <<<"$payload" 2>/dev/null)" == "permission_prompt" ]] || exit 0

# Missing callback env (a vessel with no gateway) → nothing to relay to.
[[ -n "${POSEIDON_GATEWAY_URL:-}" && -n "${POSEIDON_AUTH_TOKEN:-}" && -n "${POSEIDON_VESSEL_NAME:-}" ]] || exit 0
command -v jq >/dev/null 2>&1 || exit 0
command -v curl >/dev/null 2>&1 || exit 0
claude_helper="$(dirname "$0")/poseidon-claude"
[[ -x "$claude_helper" ]] || exit 0
tmux has-session -t "$SESSION" 2>/dev/null || exit 0

pane="$(tmux capture-pane -t "$SESSION" -p 2>/dev/null)"
[[ -n "$pane" ]] || exit 0
permission=0
grep -q 'Do you want to proceed' <<<"$pane" && permission=1

body="$("$claude_helper" dialog-parse "${POSEIDON_SESSION_KEY:-}" <<<"$pane" 2>/dev/null)" || exit 0
[[ -n "$body" ]] || exit 0

if curl -sf -m 5 -X POST "${POSEIDON_GATEWAY_URL%/}/agent/question" \
    -H "Authorization: Bearer ${POSEIDON_AUTH_TOKEN}" \
    -H "X-Poseidon-Vessel: ${POSEIDON_VESSEL_NAME}" \
    -H "Content-Type: application/json" \
    -d "$body" >/dev/null 2>&1; then
    log "relayed dialog: $(jq -rc '.questions[0].header // ""' <<<"$body" 2>/dev/null)"
    ((permission)) && date +%s >"$RELAYED"
else
    log "relay POST failed; dialog left on the pane"
fi

exit 0

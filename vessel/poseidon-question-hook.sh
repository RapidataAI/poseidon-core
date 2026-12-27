#!/usr/bin/env bash
# Poseidon dashboard-questions intercept hook (PreToolUse on
# AskUserQuestion). On dashboardQuestions vessels the operator sets
# POSEIDON_DASHBOARD_QUESTIONS=1 and the entrypoint wires this hook as the
# AskUserQuestion arm. It captures the full structured question, POSTs it to the
# gateway (which records it on the Vessel status for the dashboard to render as
# answerable buttons), and DENIES the tool so the native in-pod selector never
# shows — the agent ends its turn and is resumed later with the user's answer as
# a follow-up prompt (see gateway /agent/question + /api/sessions/{id}/answer and
# docs/design/dashboard-questions.md).
#
# Fidelity: we never replace AskUserQuestion, so the model's trained asking
# behaviour is untouched — we only intercept the call. Fail-safe: if the per-
# vessel callback env is missing, jq/curl are unavailable, the input carries no
# questions, or the POST fails, we exit 0 with no output (defer), so the agent falls
# back to the normal in-pod TUI selector rather than losing the question.
set -uo pipefail

# Missing callback env (non-dashboard origins) → defer to the native tool.
[[ -n "${POSEIDON_GATEWAY_URL:-}" && -n "${POSEIDON_AUTH_TOKEN:-}" && -n "${POSEIDON_VESSEL_NAME:-}" ]] || exit 0
command -v jq >/dev/null 2>&1 || exit 0
command -v curl >/dev/null 2>&1 || exit 0

payload="$(cat)"
tool="$(printf '%s' "$payload" | jq -r '.tool_name // ""' 2>/dev/null)"
[[ "$tool" == "AskUserQuestion" ]] || exit 0

# Pass the questions array through verbatim — its shape (question/header/
# multiSelect/options[].label/description) already matches the gateway's
# VesselQuestion, so a captured question loses nothing.
session_key="${POSEIDON_SESSION_KEY:-}"
body="$(printf '%s' "$payload" | jq -c --arg s "$session_key" \
  'if (.tool_input.questions | type) == "array" and (.tool_input.questions | length) > 0
   then {questions: .tool_input.questions, sessionKey: $s}
   else empty end' 2>/dev/null)" || exit 0

# No questions to record → defer to the native tool.
[[ -n "$body" ]] || exit 0

# Previews over the gateway's caps (question.go) would be cut mid-block: send the agent back to shorten them.
oversize="$(printf '%s' "$body" | jq -r '
  [.questions | to_entries[] | .key as $q | .value.options // [] | to_entries[]
   | {q: ($q + 1), o: (.key + 1), n: ((.value.preview // "") | utf8bytelength)}] as $p
  | ([$p[] | select(.n > 4096) | "question \(.q) option \(.o) preview is \(.n) bytes (cap 4096)"]
     + (if ([$p[].n] | add // 0) > 16384 then ["previews total \([$p[].n] | add) bytes (cap 16384 per ask)"] else [] end))
  | join("; ")' 2>/dev/null)"
if [[ -n "$oversize" ]]; then
  jq -cn --arg r "Not posted: ${oversize}. Shorten those previews (link the dump for anything longer) and call AskUserQuestion again." \
    '{hookSpecificOutput:{hookEventName:"PreToolUse",permissionDecision:"deny",permissionDecisionReason:$r}}'
  exit 0
fi

# Record the question. Only deny if it landed: a gateway hiccup falls back to the
# in-pod TUI so the user can still answer in the terminal.
if curl -sf -m 5 -X POST "${POSEIDON_GATEWAY_URL%/}/agent/question" \
    -H "Authorization: Bearer ${POSEIDON_AUTH_TOKEN}" \
    -H "X-Poseidon-Vessel: ${POSEIDON_VESSEL_NAME}" \
    -H "Content-Type: application/json" \
    -d "$body" >/dev/null 2>&1; then
  # Deny the tool: the question is answered from the dashboard, not the TUI. The
  # reason is fed back to the model — tell it to stop and await the resume.
  cat <<'DENY'
{"hookSpecificOutput":{"hookEventName":"PreToolUse","permissionDecision":"deny","permissionDecisionReason":"Your question has been posted to the user's dashboard, where they will answer it with buttons. Do NOT call AskUserQuestion again — end your turn now. You will be resumed with the user's answer as a new message when they respond."}}
DENY
fi

exit 0

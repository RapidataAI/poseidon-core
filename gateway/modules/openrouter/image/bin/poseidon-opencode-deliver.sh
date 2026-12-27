#!/usr/bin/env bash
# poseidon-opencode-deliver.sh — the opencode harness's in-pod delivery helper.
#
#   poseidon-opencode-deliver.sh deliver <workdir> [entry-id]   # prompt on stdin
#   poseidon-opencode-deliver.sh confirm <workdir> <entry-id>
#   poseidon-opencode-deliver.sh session <workdir>              # print session id
#   poseidon-opencode-deliver.sh ensure-session <workdir>       # create if absent
#   poseidon-opencode-deliver.sh model-id [model]                # normalize a model id
#   poseidon-opencode-deliver.sh provider-config                 # opencode.json's provider keys
#
# One `deliver` is one idempotent attempt that exits 0 only once the entry is READ BACK
# from the session; the contract is docs/harnesses.md#opencode-the-daemon-executes-the-pane-renders.
set -uo pipefail

# The operator's pod-exec carries the PodSpec env only, so the port defaults to the same
# literal and the daemon's Basic-auth password is read from the file the entrypoint writes.
SRV="http://127.0.0.1:${POSEIDON_OPENCODE_PORT:-18790}"
PASSWORD_FILE="${POSEIDON_OPENCODE_PASSWORD_FILE:-/run/poseidon/opencode-password}"

# Total observe budget. The prompt POST admits synchronously, so this only ever waits out a
# slow write path; the operator's 3-minute exec deadline stays far away.
POLL_BUDGET_S="${POSEIDON_OPENCODE_DELIVER_BUDGET_S:-60}"
# How long `deliver` waits for the pane wrapper's session to appear before
# creating one itself (losing that race just spawns a second session the TUI
# isn't watching, so the wait is worth it).
SESSION_WAIT_S="${POSEIDON_OPENCODE_SESSION_WAIT_S:-15}"

# The model an opencode session falls back to: OpenRouter's own id (a Claude alias names nothing there),
# or, in a pod without the OpenRouter key, the first model of the deployment's endpoint.
OPENCODE_DEFAULT_MODEL="${POSEIDON_OPENCODE_DEFAULT_MODEL:-openrouter/anthropic/claude-opus-5}"

default_model() {
    local endpoint=""
    if [[ -z "${OPENROUTER_API_KEY:-}" ]]; then
        endpoint="$(jq -r '.[0] // empty | "\(.id)/\(.models[0].id)"' <<<"${POSEIDON_OPENCODE_PROVIDERS:-[]}" 2>/dev/null)"
    fi
    printf '%s' "${endpoint:-$OPENCODE_DEFAULT_MODEL}"
}

# normalize_model renders a stored model id in OpenCode's "<provider>/<model>" form. An id that names a
# provider (openrouter/ or an endpoint's) passes untouched: the split takes only the FIRST slash. A bare id
# came from a launch default (a Claude alias) with no honest mapping, so it falls back loudly.
normalize_model() {
    local raw
    raw="$(printf '%s' "${1:-}" | tr -d '[:space:]')"
    if [[ -z "$raw" ]]; then
        default_model
        return 0
    fi
    if [[ "$raw" == */* ]]; then
        printf '%s' "$raw"
        return 0
    fi
    echo "poseidon-opencode-deliver: '$raw' names no provider; falling back to $(default_model)" >&2
    default_model
}

# provider_config prints enabled_providers (the allowlist that keeps mounted keys such as Anthropic's from
# activating) and an @ai-sdk/openai-compatible provider block per endpoint in POSEIDON_OPENCODE_PROVIDERS.
provider_config() {
    jq -c '. // [] | {enabled_providers: (["openrouter"] + map(.id))}
        + (if length == 0 then {} else {provider: (map({key: .id, value: {
            npm: "@ai-sdk/openai-compatible", name: (.name // .id),
            options: ({baseURL} + (if (.apiKeyEnv // "") != "" then {apiKey: "{env:\(.apiKeyEnv)}"} else {} end)),
            models: (.models | map({key: .id, value: ({name: (.name // .id)}
                + (if (.contextLength // 0) > 0 and (.outputLength // 0) > 0
                   then {limit: {context: .contextLength, output: .outputLength}} else {} end))}) | from_entries)
        }}) | from_entries)} end)' <<<"${POSEIDON_OPENCODE_PROVIDERS:-[]}"
}

cmd="${1:-}"
# model-id and provider-config are pure transforms the entrypoint calls while writing
# opencode.json, so they are answered before the workdir and tooling checks below.
if [[ "$cmd" == "model-id" ]]; then
    normalize_model "${2:-}"
    exit 0
fi
if [[ "$cmd" == "provider-config" ]]; then
    provider_config
    exit $?
fi

workdir="${2:-}"; entry_id="${3:-}"
[[ -n "$cmd" && -n "$workdir" ]] || { echo "usage: $0 deliver|confirm|session|ensure-session <workdir> [entry-id] | model-id [model] | provider-config" >&2; exit 2; }
command -v curl >/dev/null 2>&1 || { echo "poseidon-opencode-deliver: curl not found" >&2; exit 3; }
command -v jq >/dev/null 2>&1 || { echo "poseidon-opencode-deliver: jq not found" >&2; exit 3; }

# The PVC receipt ConfirmScript and the Guard read — identical cleaning and
# path rules to pkg/harness receiptPath, so both sides agree per entry.
receipt_path() {
    local cleaned
    cleaned="$(printf '%s' "$1" | LC_ALL=C tr -cd 'a-zA-Z0-9-')"
    [[ -n "$cleaned" ]] || return 1
    if [[ "$cleaned" != "$1" ]]; then
        cleaned="${cleaned}-$(printf '%s' "$1" | sha256sum | cut -c1-12)"
    fi
    printf '%s/.poseidon/delivered/%s' "${DATA_DIR:-/data}" "$cleaned"
}

# The opencode message id derived from a queue entry id: the server requires a
# "msg_" prefix, and deliver and confirm must derive the same one without shared state.
message_id() {
    printf 'msg_poseidon%s' "$(printf '%s' "$1" | LC_ALL=C tr -cd 'a-zA-Z0-9' | LC_ALL=C tr '[:upper:]' '[:lower:]')"
}

api() {
    curl -fsS -m 10 -u "opencode:$(cat "$PASSWORD_FILE" 2>/dev/null)" "$@"
}

# resolve_session prints the workdir's newest root session id. A server failure is NOT an
# empty result: it exits 6 rather than read as "no session yet" and mint a duplicate.
resolve_session() {
    local out
    out="$(api "$SRV/api/session?directory=$(jq -rn --arg d "$workdir" '$d|@uri')&parentID=null&order=desc" 2>&1)" || {
        echo "poseidon-opencode-deliver: serve daemon unreachable at $SRV: ${out}" >&2
        return 6
    }
    jq -r --arg dir "$workdir" \
        '[.data[] | select(.location.directory == $dir and .parentID == null)] | sort_by(.time.updated) | last | .id // empty' \
        <<<"$out" 2>/dev/null
}

create_session() {
    # plan mode seeds the session on opencode's read-only plan agent, so the pane's composer
    # plans too; deliver re-asserts the agent per prompt anyway.
    local body
    body="$(jq -cn --arg d "$workdir" --arg plan "${POSEIDON_AGENT_MODE:-build}" \
        '{location: {directory: $d}} + (if $plan == "plan" then {agent: "plan"} else {} end)')"
    api -X POST "$SRV/api/session" -H 'Content-Type: application/json' -d "$body" 2>/dev/null | jq -r '.data.id // empty'
}

# observed <session-id>: exit 0 iff the entry is in the session. A prompt queued behind a
# running turn sits in the inbox, which is as durable as the messages it drains into.
observed() {
    [[ -n "$entry_id" ]] || return 1
    local mid
    mid="$(message_id "$entry_id")"
    api "$SRV/api/session/$1/message/$mid" >/dev/null 2>&1 && return 0
    api "$SRV/api/session/$1/inbox" 2>/dev/null | jq -e --arg mid "$mid" 'any(.data[]; .id == $mid)' >/dev/null 2>&1
}

record_receipt() {
    local receipt
    receipt="$(receipt_path "$entry_id")" || return 0
    mkdir -p "$(dirname "$receipt")" && touch "$receipt"
}

case "$cmd" in
session)
    sid="$(resolve_session)" || exit $?
    [[ -n "$sid" ]] || exit 1
    printf '%s\n' "$sid"
    exit 0
    ;;
ensure-session)
    sid="$(resolve_session)" || exit $?
    if [[ -z "$sid" ]]; then
        sid="$(create_session)"
    fi
    [[ -n "$sid" ]] || exit 1
    printf '%s\n' "$sid"
    exit 0
    ;;
confirm)
    [[ -n "$entry_id" ]] || exit 1
    sid="$(resolve_session)" || exit $?
    [[ -n "$sid" ]] || exit 1
    observed "$sid" || exit 1
    record_receipt
    exit 0
    ;;
deliver) ;;
*)
    echo "poseidon-opencode-deliver: unknown command '$cmd'" >&2
    exit 2
    ;;
esac

# --- deliver -----------------------------------------------------------------
prompt="$(cat)"
[[ -n "$prompt" ]] || { echo "poseidon-opencode-deliver: empty prompt" >&2; exit 2; }

# An entry with no id delivers under a generated correlation id, which no
# receipt can confirm afterwards (the claude receipt rule).
if [[ -z "$entry_id" ]]; then
    entry_id="poseidon-$(od -An -tx8 -N8 /dev/urandom | tr -d ' \n')"
fi

# Resolve the session, waiting out the pane wrapper's create on a cold boot so
# the delivery lands in the session the TUI is watching, not a twin.
session_deadline=$(( $(date +%s) + SESSION_WAIT_S ))
sid=""
while :; do
    sid="$(resolve_session)" || exit $?
    [[ -n "$sid" ]] && break
    (( $(date +%s) < session_deadline )) || break
    sleep 2
done
if [[ -z "$sid" ]]; then
    sid="$(create_session)"
    [[ -n "$sid" ]] || { echo "poseidon-opencode-deliver: could not create a session for $workdir" >&2; exit 6; }
fi

if observed "$sid"; then
    record_receipt
    exit 0
fi

# The model and agent are session state in v2, not prompt fields: switch them before
# admitting the prompt so the per-chat override still applies to this delivery.
model="${OPENCODE_MODEL:-${POSEIDON_MODEL:-}}"
if [[ -f "$workdir/.poseidon-model" ]]; then
    file_model="$(tr -d '[:space:]' < "$workdir/.poseidon-model" 2>/dev/null)"
    [[ -n "$file_model" ]] && model="$file_model"
fi
model="$(normalize_model "$model")"
provider_id="${model%%/*}"
model_id="${model#*/}"
info="$(api "$SRV/api/session/$sid" 2>/dev/null)"
if [[ "$(jq -r '.data.model | "\(.providerID)/\(.id)"' <<<"$info" 2>/dev/null)" != "$model" ]]; then
    api -X POST "$SRV/api/session/$sid/model" -H 'Content-Type: application/json' \
        -d "$(jq -cn --arg prov "$provider_id" --arg id "$model_id" '{model: {providerID: $prov, id: $id}}')" >/dev/null 2>&1 || \
        echo "poseidon-opencode-deliver: could not switch $sid to $model; delivering on its current model" >&2
fi
if [[ "${POSEIDON_AGENT_MODE:-build}" == "plan" && "$(jq -r '.data.agent // ""' <<<"$info" 2>/dev/null)" != "plan" ]]; then
    api -X POST "$SRV/api/session/$sid/agent" -H 'Content-Type: application/json' -d '{"agent": "plan"}' >/dev/null 2>&1 || \
        echo "poseidon-opencode-deliver: could not switch $sid to the plan agent" >&2
fi

# queue, not the default steer: a prompt arriving mid-turn waits for that turn to end,
# as it did on v1 and as codex's queue does.
body="$(jq -cn --arg mid "$(message_id "$entry_id")" --arg p "$prompt" \
    '{id: $mid, text: $p, delivery: "queue"}')"

api -m 20 -X POST "$SRV/api/session/$sid/prompt" \
    -H 'Content-Type: application/json' -d "$body" >/dev/null 2>&1 || {
    echo "poseidon-opencode-deliver: prompt POST failed" >&2
    exit 7
}

deadline=$(( $(date +%s) + POLL_BUDGET_S ))
while (( $(date +%s) < deadline )); do
    if observed "$sid"; then
        record_receipt
        exit 0
    fi
    sleep 2
done
echo "poseidon-opencode-deliver: admitted but message not readable within ${POLL_BUDGET_S}s; leaving prompt queued for retry" >&2
exit 7

#!/usr/bin/env bash
# Poseidon opencode turn end — run by the Poseidon plugin when a turn ends: reads the session's newest assistant
# message back over the serve daemon's API and hands its text and token usage to poseidon-event turn.ended, or for a
# failed turn the error to turn.failed. opencode turns have no record to fork from, so no anchor is sent.
#
#   poseidon-opencode-turn-end.sh <session-id> [completed|interrupted|error <message>]
set -uo pipefail

sid="${1:-}"
reason="${2:-completed}"
error="${3:-execution failed}"
[[ -n "$sid" ]] || exit 0
command -v jq >/dev/null 2>&1 || exit 0
BIN="${POSEIDON_BIN:-/opt/poseidon/bin}"

SRV="http://127.0.0.1:${POSEIDON_OPENCODE_PORT:-18790}"
PASSWORD_FILE="${POSEIDON_OPENCODE_PASSWORD_FILE:-/run/poseidon/opencode-password}"

msgs="$(curl -fsS -m 10 -u "opencode:$(cat "$PASSWORD_FILE" 2>/dev/null)" \
    "$SRV/api/session/$sid/message?type=assistant&order=desc&limit=50" 2>/dev/null || true)"
# The turn still ends when the daemon cannot say what it answered.
[[ -n "$msgs" ]] || msgs='{}'

if [[ -n "${POSEIDON_AGENT_OTLP_ENDPOINT:-}" ]]; then
    sid_safe="$(printf '%s' "$sid" | LC_ALL=C tr -cd 'a-zA-Z0-9')"
    otel_dir="${DATA_DIR:-/data}/.opencode"
    mkdir -p "$otel_dir" 2>/dev/null || true
    otel_mark="$otel_dir/otel-$sid_safe"
    last_otel_id="$(cat "$otel_mark" 2>/dev/null || true)"
    newest_id="$(jq -r '.data[0].id // ""' <<<"$msgs" 2>/dev/null || true)"
    if [[ -n "$newest_id" && "$newest_id" != "$last_otel_id" ]]; then
        printf '%s' "$newest_id" > "$otel_mark" 2>/dev/null || true
        # shellcheck disable=SC2016 # jq's own syntax
        otel_ndjson="$(jq -c --arg sid "$sid" --arg stop "$last_otel_id" '
            [ foreach (.data // [])[] as $m (false; . or ($stop != "" and $m.id == $stop); if . then empty else $m end) ]
            | reverse[]
            | (if (.providerID // "") != "" and (.modelID // "") != "" then "\(.providerID)/\(.modelID)"
               elif (.model | type) == "object" then
                 (if (.model.providerID // "") != "" and (.model.id // "") != "" then "\(.model.providerID)/\(.model.id)"
                  else (.model.id // .model.modelID // "") end)
               elif (.modelID | type) == "string" then .modelID
               elif (.model | type) == "string" then .model
               else "" end) as $model
            | (.time.completed // .time.created // "") as $ts
            | ([.content[]? | select(.type == "text") | .text] | join("\n")) as $txt
            | (if .tokens != null then
                {event: "api_request", timestamp: $ts, session_id: $sid, model: $model,
                 tokens: {input: (.tokens.input // 0),
                          output: ((.tokens.output // 0) + (.tokens.reasoning // 0)),
                          cache_read: (.tokens.cache.read // 0), cache_creation: (.tokens.cache.write // 0)},
                 cost_usd: (.cost // 0)}
               else empty end),
              (if ($txt | test("\\S")) then
                {event: "assistant_response", timestamp: $ts, session_id: $sid, model: $model, response: $txt}
               else empty end)
        ' <<<"$msgs" 2>/dev/null || true)"
        if [[ -n "$otel_ndjson" ]]; then
            ( printf '%s\n' "$otel_ndjson" | "$BIN/poseidon-init" emit-otel --service opencode ) </dev/null >/dev/null 2>&1 &
            disown 2>/dev/null || true
        fi
    fi
fi

# The newest assistant message's text, joined; an errored turn carries none.
last="$(jq -c '.data[0]
             | {id: .id,
                text: ([.content[]? | select(.type == "text") | .text] | join("\n")),
                usage: (.tokens
                  | if . == null then null else
                      {input: (.input // 0),
                       output: (.output // 0),
                       cacheRead: (.cache.read // 0),
                       cacheCreation: (.cache.write // 0)}
                    end)}' <<<"$msgs" 2>/dev/null)"
msg_id="$(jq -r '.id // ""' <<<"$last" 2>/dev/null)"

# A turn end can be reported more than once, each reading the same newest message: its text goes out once.
if [[ -n "$msg_id" ]]; then
    marker="/tmp/poseidon-opencode-relayed-$(printf '%s' "$sid" | LC_ALL=C tr -cd 'a-zA-Z0-9')"
    if [[ "$(cat "$marker" 2>/dev/null)" == "$msg_id" ]]; then
        last='{}'
    else
        printf '%s' "$msg_id" > "$marker" 2>/dev/null || true
    fi
fi

if [[ "$reason" == error ]]; then
    jq -nc --arg error "$error" --arg cwd "${POSEIDON_WORKDIR:-$PWD}" '{error: $error, cwd: $cwd}' \
        | "$BIN"/poseidon-event turn.failed
    exit 0
fi
jq -c --arg reason "$reason" --arg cwd "${POSEIDON_WORKDIR:-$PWD}" \
    '{text: (.text // ""), reason: $reason, cwd: $cwd} + (if .usage == null then {} else {usage} end)' <<<"${last:-"{}"}" \
    | "$BIN"/poseidon-event turn.ended
exit 0

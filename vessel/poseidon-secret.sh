#!/usr/bin/env bash
# poseidon-secret set NAME [LAYER] < value   — LAYER: user (default), org, run/user or run/org
# poseidon-secret rm NAME [LAYER]  |  poseidon-secret refresh
# Writes as the vessel owner with their rights, then rewrites the env file the next command sources.
set -euo pipefail

usage() {
    sed -n '2,4p' "$0" | sed 's/^# \{0,1\}//' >&2
    exit 2
}

refresh() { poseidon-init env >/dev/null; }

cmd="${1:-}"
case "$cmd" in
    set | rm)
        name="${2:-}"
        layer="${3:-user}"
        [[ -n "$name" ]] || usage
        if [[ "$cmd" == set ]]; then
            [[ ! -t 0 ]] || { echo "poseidon-secret: pipe the value on stdin" >&2; exit 2; }
            value="$(cat)"
            body="$(jq -n --arg v "$value" --arg s "${POSEIDON_SESSION_KEY:-}" '{value: $v, sessionKey: $s}')"
            out="$(printf '%s' "$body" | poseidon-api "/agent/secrets/${layer}/${name}" -X PUT \
                -H "Content-Type: application/json" --data-binary @-)"
        else
            key="$(jq -rn --arg s "${POSEIDON_SESSION_KEY:-}" '$s | @uri')"
            out="$(poseidon-api "/agent/secrets/${layer}/${name}?sessionKey=${key}" -X DELETE)"
        fi
        # The write already landed; a failed env/MCP re-render must not make it look refused.
        refresh || echo "poseidon-secret: WARN: secret ${cmd} saved, but the env file or MCP servers were not re-rendered" >&2
        printf '%s\n' "$out"
        ;;
    refresh) refresh ;;
    *) usage ;;
esac

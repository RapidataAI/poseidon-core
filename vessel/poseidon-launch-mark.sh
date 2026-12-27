#!/usr/bin/env bash
# One hash over what a pane's agent reads only at launch: secrets, the MCP servers poseidon-init last
# rendered for any harness, and the OAuth MCP servers its account has connected. The wrappers record it;
# poseidon-env-hook.sh respawns the pane when it moves.
mcp="${DATA_DIR:-/data}/.poseidon/mcp-servers.json"
conn=""
if grep -qs '/agent/mcp/' "$mcp" && [[ -n "${POSEIDON_GATEWAY_URL:-}" && -n "${POSEIDON_AUTH_TOKEN:-}" ]]; then
    # An unreachable gateway reuses the last answer and nothing connected hashes as no file, so neither
    # a blip nor an old gateway's 405 reads as a change.
    conn="/run/poseidon/mcp-connected/$(printf '%s' "${POSEIDON_SESSION_KEY:-}" | md5sum | cut -d' ' -f1)"
    if body="$(curl -sf --connect-timeout 2 --max-time 4 \
        -H "Authorization: Bearer ${POSEIDON_AUTH_TOKEN}" \
        -H "X-Poseidon-Vessel: ${POSEIDON_VESSEL_NAME:-}" \
        -H "X-Poseidon-Session: ${POSEIDON_SESSION_KEY:-}" \
        "${POSEIDON_GATEWAY_URL%/}/agent/mcp/" 2>/dev/null)"; then
        if [[ "$body" == '{"connected":{}}' ]]; then
            rm -f "$conn"
        else
            mkdir -p "${conn%/*}" 2>/dev/null && printf '%s' "$body" > "$conn.$$" 2>/dev/null && mv -f "$conn.$$" "$conn"
        fi
    fi
fi
cat "${POSEIDON_ENV_FILE:-/run/poseidon/env}" "$mcp" ${conn:+"$conn"} 2>/dev/null \
    | sha256sum | cut -d' ' -f1

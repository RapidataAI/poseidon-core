#!/usr/bin/env bash
# Stop hook: when secrets, .mcp.json or connected OAuth servers changed since this pane's agent launched,
# respawn the pane (--continue keeps the conversation), so MCP servers and the harness see the new ones.
set -uo pipefail

payload="$(cat 2>/dev/null || true)"
workdir="${POSEIDON_WORKDIR:-$PWD}"
hash="$(printf '%s' "$workdir" | md5sum | cut -d' ' -f1)"
# A respawn kills the pane's whole process tree, background shells and subagents included.
busy="$(printf '%s' "$payload" | jq -r 'if (.background_tasks | type) == "array" then (.background_tasks | length) else 0 end' 2>/dev/null || echo 0)"
[[ "$busy" == "0" ]] || exit 0
# The Stop time tells the delivery path (pkg/harness) the agent is idle, so it can do the respawn
# itself when a prompt lands inside the window below.
stopped_at="$(date +%s)"
mkdir -p /tmp/poseidon-stopped 2>/dev/null && echo "$stopped_at" > "/tmp/poseidon-stopped/$hash" 2>/dev/null
[[ -n "${TMUX_PANE:-}" ]] || exit 0

mark="/run/poseidon/launched/$hash"
[[ -f "$mark" ]] || exit 0
current="$("${POSEIDON_BIN:-/opt/poseidon/bin}"/poseidon-launch-mark)"
[[ "$current" != "$(cat "$mark" 2>/dev/null)" ]] || exit 0

wrapper="${POSEIDON_WRAPPER:-}"
[[ -n "$wrapper" ]] || exit 0
if [[ -n "${POSEIDON_SESSION_KEY:-}" ]]; then
    launch="POSEIDON_SESSION_KEY=$(printf '%q' "$POSEIDON_SESSION_KEY") $wrapper $(printf '%q' "$workdir")"
else
    launch="$wrapper"
fi
# Detached and delayed so the other Stop hooks finish; a prompt submitted meanwhile (the submit
# mark moved past this Stop) means the agent is working again, so the respawn waits for the next Stop.
# shellcheck disable=SC2016  # expanded by the detached bash, from its positional args
setsid nohup bash -c '
    sleep 8
    [[ "$(cat "/run/poseidon/launched/$4" 2>/dev/null)" != "$(${POSEIDON_BIN:-/opt/poseidon/bin}/poseidon-launch-mark)" ]] || exit 0
    [[ "$(cat "/tmp/poseidon-submits/$4" 2>/dev/null || echo 0)" -lt "$5" ]] || exit 0
    tmux respawn-pane -k -t "$1" -c "$2" "$3"
' _ "$TMUX_PANE" "$workdir" "$launch" "$hash" "$stopped_at" >/dev/null 2>&1 < /dev/null &
exit 0

#!/usr/bin/env bash
# Stop hook: syncs Claude Code's auto-memory with the owner's copy on the gateway
# (poseidon-init memory), detached so a slow gateway never holds up the turn.
[[ "${POSEIDON_DISABLE_USER_MEMORY:-0}" == "1" ]] && exit 0
cat >/dev/null 2>&1 || true
setsid nohup "${POSEIDON_BIN:-/opt/poseidon/bin}"/poseidon-init memory >/dev/null 2>&1 < /dev/null &
exit 0

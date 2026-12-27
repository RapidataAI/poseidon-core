#!/usr/bin/env bash
# Shared elapsed-since-pod-start logger, sourced by processes that run detached
# from the entrypoint (the pane wrapper, the Stop hook). entrypoint.sh
# stamps the pod-start epoch-ms into $POSEIDON_BOOT_T0_FILE (a container-local,
# fresh-per-pod path); poseidon_boot_phase reads it and emits the same
# `INFO: [boot +N.NNNs] <phase>` marker the entrypoint logs, so a phase that
# happens AFTER the readiness marker is grep-able alongside the boot ones.
#
# Best-effort by construction: a missing or garbled T0 makes it a silent no-op,
# so it can never break a session.
POSEIDON_BOOT_T0_FILE="${POSEIDON_BOOT_T0_FILE:-/tmp/.poseidon-boot-t0-ms}"

poseidon_boot_phase() {
    local t0 now elapsed msg
    [[ -r "$POSEIDON_BOOT_T0_FILE" ]] || return 0
    t0="$(<"$POSEIDON_BOOT_T0_FILE")"
    [[ "$t0" =~ ^[0-9]+$ ]] || return 0
    now="$(date +%s%3N)"
    elapsed=$(( now - t0 ))
    (( elapsed < 0 )) && elapsed=0
    printf -v msg 'INFO: [boot +%d.%03ds] %s' "$(( elapsed / 1000 ))" "$(( elapsed % 1000 ))" "$*"
    # Route to the container's PID 1 stdout so the line lands in `kubectl logs`
    # even though the caller runs detached (inside tmux, or as a hook under
    # the agent). Fall back to this process's own stderr when that fd isn't
    # writable (e.g. a local docker run where the caller is not in the pod).
    if [[ -w /proc/1/fd/1 ]] && printf '%s\n' "$msg" > /proc/1/fd/1 2>/dev/null; then
        return 0
    fi
    printf '%s\n' "$msg" >&2
}

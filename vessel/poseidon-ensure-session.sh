#!/usr/bin/env bash
# poseidon-ensure-session.sh — idempotently ensure a detached tmux session
# running the same wrapper the base `agent` session uses.
#
# Usage: ensure_session <session_name> [workdir]
#
# Sourcing this file defines the `ensure_session` function. Executing it
# directly runs that function with the script's positional arguments, so it
# works both as `source poseidon-ensure-session.sh` and as a standalone
# `poseidon-ensure-session.sh <name> [workdir]` invocation.


# shellcheck source=/dev/null
. "$(dirname "${BASH_SOURCE[0]}")"/poseidon-harness.sh

# Seed the workspace's AGENTS.md and skills/ into a per-chat workdir
# (/data/sessions/<session>); skills/ is a symlink so the chat sees the same farm.
# Idempotent; a no-op for the workspace itself. poseidon-init refresh rewrites the copy.
seed_workdir_context() {
    local workdir="$1"
    local ws="${DATA_DIR:-/data}/workspace"
    [[ "$workdir" -ef "$ws" ]] && return 0

    [[ ! -f "$workdir/AGENTS.md" ]] && [[ -f "$ws/AGENTS.md" ]] \
        && cp "$ws/AGENTS.md" "$workdir/AGENTS.md"
    [[ ! -e "$workdir/skills" ]] && [[ -d "$ws/skills" ]] \
        && ln -s "$ws/skills" "$workdir/skills"
    return 0
}

# A new workdir gets the harness's own first-run state (trust, its context dirs) before the pane starts
# there, or the CLI may block on a dialog and the delivered prompt never runs.
prepare_harness_workdir() {
    local hdir
    hdir="$(poseidon_harness_dir "${POSEIDON_HARNESS:-}")" || return 0
    poseidon_harness_step "$hdir" prepare-workdir "$1" \
        || echo "ensure_session: $hdir/prepare-workdir failed for $1" >&2
    return 0
}

ensure_session() {
    local session_name="$1"
    local workdir="${2:-${DATA_DIR:-/data}/sessions/${session_name}}"

    if [[ -z "$session_name" ]]; then
        echo "ensure_session: session name is required" >&2
        return 2
    fi

    # Idempotent: a live session of this name is left untouched (exact match via =).
    if tmux has-session -t "=$session_name" 2>/dev/null; then
        return 0
    fi

    mkdir -p "$workdir"

    prepare_harness_workdir "$workdir"
    seed_workdir_context "$workdir"

    # -c sets the pane's start dir; we also pass $workdir to the wrapper as $1 so
    # the agent itself launches there (the wrapper otherwise cd's to /data/workspace,
    # which would land every chat's transcript in one shared dir and defeat
    # per-chat reply routing). Quote the path inside the command string so tmux's
    # `sh -c` keeps it a single argument.
    #
    # Pass POSEIDON_SESSION_KEY via tmux -e so it reaches the wrapper, the agent, and
    # activity hook without shell interpolation (tmux runs commands under its server env).
    [[ -n "${POSEIDON_WRAPPER:-}" ]] || { echo "ensure_session: POSEIDON_WRAPPER is unset" >&2; return 1; }
    local launch="$POSEIDON_WRAPPER \"$workdir\""
    local session_key="${POSEIDON_SESSION_KEY:-}"
    local -a tmux_args=(-d -s "$session_name" -c "$workdir")
    if [[ -n "$session_key" ]]; then
        tmux_args+=(-e "POSEIDON_SESSION_KEY=$session_key")
    fi
    tmux new-session "${tmux_args[@]}" "$launch"
}

# Run directly (not sourced) → act as a CLI entrypoint.
if [[ "${BASH_SOURCE[0]}" == "${0}" ]]; then
    ensure_session "$@"
fi

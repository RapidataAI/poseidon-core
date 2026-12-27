#!/usr/bin/env bash
# poseidon-ttyd-attach.sh — ttyd command target for cli-mode Vessel pods.
#
# ttyd is launched with --url-arg, so the dashboard can open
# https://<vessel>.<baseDomain>/?arg=<chat-session-key> to land the browser in
# a shared vessel's extra chat (its own tmux session). With no arg — a plain
# subdomain visit, or any single-chat vessel — it attaches to the
# pre-spawned base `agent` session.
#
# Kept in lockstep with the entrypoint's pre-spawn, poseidon-ensure-session.sh and
# the harness's wrapper, so a chat resolves to ONE tmux session.
set -uo pipefail

# ttyd inherits only its own launch env: restore the launch snapshot (PATH, the
# harness's env, operator-injected vars) so tmux and the wrapper resolve.
if [[ -f "${POSEIDON_RUNTIME_DIR:-/run/poseidon/runtime}/cli-env" ]]; then
    # shellcheck source=/dev/null  # rewritten by entrypoint.sh every boot
    . "${POSEIDON_RUNTIME_DIR:-/run/poseidon/runtime}/cli-env"
fi
command -v tmux >/dev/null 2>&1 || \
    export PATH="${POSEIDON_BIN:+$POSEIDON_BIN:}$HOME/.local/bin:/usr/local/bin:/usr/bin:/bin:$PATH"

ENSURE_SESSION=${POSEIDON_BIN:-/opt/poseidon/bin}/poseidon-ensure-session.sh
# The entrypoint exports the harness's wrapper into the env snapshot sourced above.
WRAPPER="${POSEIDON_WRAPPER:?the entrypoint exports POSEIDON_WRAPPER}"

# Pick the tmux target from the client-supplied --url-arg ($1). We NEVER execute
# it — ttyd hands it to us as a positional arg, not a shell command. Strict
# validation matters: it blocks tmux selector injection (names with '.'/':'/
# whitespace, read as window/pane refs) and any attempt to smuggle other args.
# Only a per-chat key (`chat-<hex>`, or a public id `cht_<base62>`) is
# honoured; everything else — including no arg at all —
# falls back to the base `agent` session, so single-session vessels are
# unaffected.
session=agent
requested="$(printf '%s' "${1:-}" | tr -d '[:space:]')"
if [[ "$requested" =~ ^(chat-[0-9a-f]+|cht_[0-9A-Za-z]{14})$ ]]; then
    session="$requested"
fi

if [[ "$session" != agent ]]; then
    # Per-chat session: spawn it on demand in its own workdir (idempotent — a
    # live session is left untouched), then attach. Same helper and
    # POSEIDON_SESSION_KEY tagging the operator's prompt delivery uses, so browser
    # and delivery converge on one session per chat.
    if POSEIDON_SESSION_KEY="$session" "$ENSURE_SESSION" "$session"; then
        exec tmux attach -t "$session"
    fi
    echo "poseidon: could not start chat session '$session'; attaching to the default session instead." >&2
fi

# Base `agent` session: attach to the live pre-spawn, else recreate it.
# No `exec` on the attach so a missing session falls through to the recreate.
tmux attach -t agent 2>/dev/null || \
    exec tmux new-session -A -s agent "$WRAPPER"

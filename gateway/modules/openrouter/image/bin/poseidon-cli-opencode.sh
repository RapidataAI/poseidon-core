#!/bin/bash
# Launch the opencode TUI in cli-mode tmux — the opencode-harness sibling of
# poseidon-cli-claude.sh, kept in the same shape: recover the launch env,
# resolve the workdir's model/prompt, resume the existing conversation, and
# drop to a shell when the agent exits so the pane never collapses to
# "[exited]".
#
# The TUI connects to the shared serve daemon (`--server`), which owns and runs every session,
# and resumes the SESSION ID resolved for this workdir; see docs/harnesses.md.
set -uo pipefail

if [[ -f "${POSEIDON_RUNTIME_DIR:-/run/poseidon/runtime}/cli-env" ]]; then
    # shellcheck source=/dev/null  # rewritten by entrypoint.sh every boot
    . "${POSEIDON_RUNTIME_DIR:-/run/poseidon/runtime}/cli-env"
fi
MOD_BIN="$(dirname "$(readlink -f "$0")")"
command -v opencode >/dev/null 2>&1 || \
    export PATH="${POSEIDON_BIN:+$POSEIDON_BIN:}${MOD_BIN}:$HOME/.local/bin:$HOME/.local/share/mise/shims:/usr/local/bin:$PATH"

SRV="http://127.0.0.1:${POSEIDON_OPENCODE_PORT:-18790}"
DELIVER="${MOD_BIN}/poseidon-opencode-deliver.sh"
# Splitting the helper's stdout (the session id) from its stderr (the reason it
# failed) needs somewhere to put the id; a temp file keeps both readable
# without a subshell swallowing one of them. Removed as soon as it is consumed
# rather than on an EXIT trap, because every path out of this script is an
# `exec` — which replaces the process and never runs the trap.
SID_FILE="$(mktemp)"

cd "${1:-/data/workspace}" || exit 1
# Secrets after the env snapshot, so a user's value wins over the pod's; the mark is what
# poseidon-env-hook.sh compares to respawn this pane once secrets or .mcp.json change.
# shellcheck source=/dev/null
. "${POSEIDON_BIN:-/opt/poseidon/bin}"/poseidon-env.sh
mkdir -p /run/poseidon/launched 2>/dev/null && \
    "${POSEIDON_BIN:-/opt/poseidon/bin}"/poseidon-launch-mark > "/run/poseidon/launched/$(printf '%s' "$PWD" | md5sum | cut -d' ' -f1)" 2>/dev/null || true
export DISPLAY="${DISPLAY-:0}"

# Model: the operator's launch env, overridden per chat by the on-PVC
# .poseidon-model file (same file and precedence as the claude wrapper, so the
# operator's model-respawn logic works unchanged). The TUI takes no
# model flag — the model that matters rides each delivered prompt (see
# poseidon-opencode-deliver.sh), and the entrypoint's config default covers the
# composer — so all this wrapper owns is the active-model marker the operator's
# respawn check compares against.
MODEL="${OPENCODE_MODEL:-${POSEIDON_MODEL:-}}"
if [[ -f .poseidon-model ]]; then
    file_model="$(tr -d '[:space:]' < .poseidon-model 2>/dev/null)"
    [[ -n "$file_model" ]] && MODEL="$file_model"
fi
printf '%s' "$MODEL" > .poseidon-model-active 2>/dev/null || true

if ! command -v opencode >/dev/null 2>&1; then
    echo "WARNING: opencode not found on PATH ($PATH) — dropping to a shell." >&2
    exec bash -l
fi

if [[ -r ${POSEIDON_BIN:-/opt/poseidon/bin}/poseidon-boot-phase.sh ]]; then
    # shellcheck source=/dev/null
    if . "${POSEIDON_BIN:-/opt/poseidon/bin}"/poseidon-boot-phase.sh 2>/dev/null; then
        poseidon_boot_phase "opencode session launching" || true
    fi
fi

# Resolve (or mint) this workdir's session before any delivery arrives, retrying: a cold
# daemon can answer readiness before it serves a session write, and losing that drops the pane to a shell.
SESSION_ATTEMPT_BUDGET_S="${POSEIDON_OPENCODE_LAUNCH_WAIT_S:-45}"
SID=""
ensure_err=""
deadline=$(( $(date +%s) + SESSION_ATTEMPT_BUDGET_S ))
while :; do
    ensure_err="$("$DELIVER" ensure-session "$PWD" 2>&1 >"$SID_FILE")" && SID="$(cat "$SID_FILE")"
    [[ -n "$SID" ]] && break
    (( $(date +%s) < deadline )) || break
    sleep 1
done
rm -f "$SID_FILE"

# A still-present prompt file means the boot seed never reached the agent
# (crash between staging and launch) — admit it through the daemon under a
# fresh correlation id. Only a confirmed admit removes the file, so a daemon
# that isn't up yet retries on the next respawn instead of losing the prompt.
PROMPT_FILE="${DATA_DIR:-/data}/.poseidon-initial-prompt"
if [[ -f "$PROMPT_FILE" && -n "$SID" ]]; then
    if "$DELIVER" deliver "$PWD" < "$PROMPT_FILE" >/dev/null 2>&1; then
        rm -f "$PROMPT_FILE"
    else
        echo "WARNING: boot-seed prompt not admitted yet; keeping it for the next launch." >&2
    fi
fi

if [[ -z "$SID" ]]; then
    echo "WARNING: could not open an opencode session at $SRV after ${SESSION_ATTEMPT_BUDGET_S}s — dropping to a shell." >&2
    [[ -n "$ensure_err" ]] && echo "         last error: ${ensure_err}" >&2
    echo "         (run poseidon-cli-opencode.sh to retry; see /data/opencode-serve.log)" >&2
    exec bash -l
fi

OPENCODE_PASSWORD="$(cat "${POSEIDON_OPENCODE_PASSWORD_FILE:-/run/poseidon/opencode-password}" 2>/dev/null)" \
    opencode --server "$SRV" --session "$SID"
status=$?
echo >&2
echo "opencode exited (status ${status}). Dropping to a shell — run poseidon-cli-opencode.sh to relaunch." >&2
exec bash -l

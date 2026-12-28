#!/bin/bash
# Launch claude in cli-mode tmux, resuming the most recent conversation
# on the PVC if this Vessel has been booted before. The sentinel is
# written by entrypoint.sh after a successful first boot. Called from
# both the entrypoint's tmux pre-spawn and the attach recreate path.
set -uo pipefail

# Recover the launch environment on the attach recreate path, which doesn't inherit
# it: without it `claude` isn't on PATH and --continue can't find the PVC conversation.
if [[ -f "${POSEIDON_RUNTIME_DIR:-/run/poseidon/runtime}/cli-env" ]]; then
    # shellcheck source=/dev/null  # rewritten by entrypoint.sh every boot
    . "${POSEIDON_RUNTIME_DIR:-/run/poseidon/runtime}/cli-env"
fi
# Hard fallbacks for a missing/partial snapshot. Mirrors
# /etc/profile.d/poseidon-path.sh (images/os/Dockerfile).
command -v claude >/dev/null 2>&1 || \
    export PATH="${POSEIDON_BIN:+$POSEIDON_BIN:}$HOME/.local/bin:$HOME/.local/share/mise/shims:/usr/local/bin:$HOME/.claude/bin:$PATH"
DATA_DIR="${DATA_DIR:-/data}"
export CLAUDE_CONFIG_DIR="${CLAUDE_CONFIG_DIR:-$DATA_DIR/.claude}"

# Working directory. The default `claude` session (and every single-session cli
# vessel) is launched with no argument and runs in $DATA_DIR/workspace. A shared
# vessel's extra chat is launched by poseidon-ensure-session.sh
# with its own dir as $1 ($DATA_DIR/sessions/<session-key>), so each chat gets its own
# cwd — hence its own Claude transcript dir — and the streamer can tell whose
# reply is whose (see poseidon-chat-stream.sh).
cd "${1:-$DATA_DIR/workspace}" || exit 1
# Secrets after the env snapshot, so a user's value wins over the pod's; the mark is what
# poseidon-env-hook.sh compares to respawn this pane once secrets or .mcp.json change.
# shellcheck source=/dev/null
. "${POSEIDON_BIN:-/opt/poseidon/bin}"/poseidon-env.sh
mkdir -p /run/poseidon/launched 2>/dev/null && \
    "${POSEIDON_BIN:-/opt/poseidon/bin}"/poseidon-launch-mark > "/run/poseidon/launched/$(printf '%s' "$PWD" | md5sum | cut -d' ' -f1)" 2>/dev/null || true
# Without this floor the bare `claude` CLI takes Anthropic's stock default.
MODEL="${POSEIDON_MODEL:-claude-opus-5-5}"
# Per-chat model override. When the user changes this chat's model from the
# dashboard, the operator writes the chosen id into .poseidon-model in this
# session's workdir (our cwd) on the PVC — so the choice survives sleep/wake and
# is scoped to this chat (another chat in the same pod keeps its own). It wins
# over the pod-wide POSEIDON_MODEL; an absent file means "no override".
if [[ -f .poseidon-model ]]; then
    file_model="$(tr -d '[:space:]' < .poseidon-model 2>/dev/null)"
    [[ -n "$file_model" ]] && MODEL="$file_model"
fi
# Record the model we're actually launching with, so the operator can tell when a
# later change needs a relaunch (it compares this marker against the new desired
# model and only respawns this pane on a mismatch — see cli_inject.go). The
# marker keeps the STORED id: the operator's respawn comparison reads both
# sides in that form, and a stripped marker would mismatch forever.
printf '%s' "$MODEL" > .poseidon-model-active 2>/dev/null || true
# An OpenRouter-backed session stores its id with the openrouter/ provider
# prefix (how the picker, the CR and the markers all spell it), but the id
# OpenRouter's Anthropic-compatible endpoint resolves is the bare vendor/model
# — so the prefix comes off only here, at the --model argument.
LAUNCH_MODEL="${MODEL#openrouter/}"
# Reasoning effort, from vessel.Spec.Effort via the operator, overridden per chat
# by the on-PVC .poseidon-effort file the operator writes when the dashboard
# changes this chat's effort. Tested for EXISTENCE, not contents: an empty file is
# the explicit "no --effort flag at all", which an absent one cannot express.
if [[ -f .poseidon-effort ]]; then
    EFFORT="$(tr -d '[:space:]' < .poseidon-effort 2>/dev/null)"
else
    EFFORT="${POSEIDON_EFFORT:-}"
fi
# Record what we launch with so the operator can tell when a later change needs a
# relaunch (it compares this marker against the desired level — see claude.go).
printf '%s' "$EFFORT" > .poseidon-effort-active 2>/dev/null || true
# An array, so an unset effort means no flag at all rather than an empty
# --effort, which the harness warns about.
EFFORT_ARGS=()
if [[ -n "$EFFORT" ]]; then
    EFFORT_ARGS=(--effort "$EFFORT")
fi
# Vessel.spec.prompt, staged by entrypoint.sh. Consumed
# (deleted) on first launch and passed to claude as the initial
# positional prompt, so the agent starts working before the user even
# attaches. If the file is still present, the prompt has NOT reached claude yet
# (e.g. a crash between staging and launch), so prefer a fresh
# prompt-seeded REPL over --continue'ing a prior session.
PROMPT_FILE="${DATA_DIR:-/data}/.poseidon-initial-prompt"

# inherit_records lists a resumed-and-forked transcript's records for poseidon-chat-stream.sh to
# skip: the new transcript repeats them, and the chat already shows them.
inherit_records() {
    local d="$DATA_DIR/.poseidon-chat-stream.d"
    mkdir -p "$d" 2>/dev/null && jq -r 'select(.uuid != null) | .uuid' "$1" >> "$d/inherited" 2>/dev/null || true
}

# cut_transcript copies transcript $1 through record $2 into dir $3 as a new conversation and prints
# its id. Claude Code honours --resume-session-at only in print mode, so the pane resumes this copy.
cut_transcript() {
    local id
    id="$(cat /proc/sys/kernel/random/uuid)"
    mkdir -p "$3" && awk -v at="\"uuid\":\"$2\"" '{ print } index($0, at) { found = 1; exit } END { exit !found }' \
        "$1" > "$3/$id.jsonl" && { printf '%s' "$id"; return 0; }
    rm -f "$3/$id.jsonl"
    return 1
}

# cut_failed says in the chat, not only in the pane, that the agent starts without the conversation
# the chat shows: resuming it whole would remember turns the chat cut away.
cut_failed() {
    echo "poseidon: $1" >&2
    jq -n --arg text "$1" --arg key "${POSEIDON_SESSION_KEY:-}" '{text: $text} + (if $key == "" then {} else {sessionKey: $key} end)' |
        "${POSEIDON_BIN:-/opt/poseidon/bin}"/poseidon-api /agent/chat/command -X POST -H 'Content-Type: application/json' \
            --data-binary @- --max-time 10 >/dev/null 2>&1 || true
}

# pane_binding changes each time a claude in this pane starts a conversation (poseidon-pane-register-hook.sh).
pane_binding() {
    stat -c '%i %y' "$DATA_DIR/.poseidon-chat-stream.d/panes/$(printf '%s' "${POSEIDON_SESSION_KEY:-}" | md5sum | cut -d' ' -f1)" 2>/dev/null
}

# launch_claude picks the startup mode and blocks until claude exits, returning
# its status. Deliberately NOT exec'd: we must regain control when claude quits
# so we can drop the user into a shell (below) rather than letting the tmux
# pane collapse to "[exited]" — which destroys the session and strands every
# subsequent re-attach.
launch_claude() {
    # A dashboard rewind: resume this session's own conversation cut at the recorded record,
    # or start fresh when nothing before the retried message was anchored.
    if [[ -f .poseidon-rewind-at ]]; then
        local rw_at rw_dir rw_src rw_id=""
        rw_at="$(tr -d '[:space:]' < .poseidon-rewind-at)"
        rm -f .poseidon-rewind-at
        rw_dir="$CLAUDE_CONFIG_DIR/projects/$(printf '%s' "$PWD" | tr -c 'A-Za-z0-9' '-')"
        if [[ -n "$rw_at" ]]; then
            rw_src="$(grep -l -F "\"uuid\":\"$rw_at\"" "$rw_dir"/*.jsonl 2>/dev/null | xargs -r ls -t | head -n1)"
            if [[ -n "$rw_src" ]] && rw_id="$(cut_transcript "$rw_src" "$rw_at" "$rw_dir")"; then
                inherit_records "$rw_src"
                claude --dangerously-skip-permissions --model "$LAUNCH_MODEL" "${EFFORT_ARGS[@]}" \
                    --resume "$rw_id" --fork-session
                return $?
            fi
            cut_failed "The retry could not rewind the agent: the message it rewinds to is not in its conversation, so the agent starts with no memory of this chat."
        fi
        claude --dangerously-skip-permissions --model "$LAUNCH_MODEL" "${EFFORT_ARGS[@]}"
        return $?
    fi
    # A forked chat's first launch: resume the source's conversation under a new id, cut at the
    # fork's message when it names one.
    if [[ -f .poseidon-fork-from && ! -f .poseidon-forked ]]; then
        touch .poseidon-forked
        local src_dir dst_dir src at="" id=""
        src_dir="$CLAUDE_CONFIG_DIR/projects/$(tr -c 'A-Za-z0-9\n' '-' < .poseidon-fork-from)"
        dst_dir="$CLAUDE_CONFIG_DIR/projects/$(printf '%s' "$PWD" | tr -c 'A-Za-z0-9' '-')"
        [[ -f .poseidon-fork-at ]] && at="$(tr -d '[:space:]' < .poseidon-fork-at)"
        if [[ -n "$at" ]]; then
            src="$(grep -l -F "\"uuid\":\"$at\"" "$src_dir"/*.jsonl 2>/dev/null | xargs -r ls -t | head -n1)"
            if [[ -z "$src" ]] || ! id="$(cut_transcript "$src" "$at" "$dst_dir")"; then
                cut_failed "This fork could not start at the chosen message: it is not in the source conversation, so the agent starts with no memory of this chat."
                claude --dangerously-skip-permissions --model "$LAUNCH_MODEL" "${EFFORT_ARGS[@]}"
                return $?
            fi
        else
            src="$(find "$src_dir" -maxdepth 1 -name '*.jsonl' -printf '%T@ %p\n' 2>/dev/null | sort -rn | head -n1 | cut -d' ' -f2-)"
            [[ -n "$src" ]] && mkdir -p "$dst_dir" && cp "$src" "$dst_dir/" && id="$(basename "$src" .jsonl)"
        fi
        if [[ -n "$id" ]]; then
            inherit_records "$src"
            # The source chat is usually still running: without this boundary the fork restores its
            # background tasks as orphans and resumes the same workflow runs and crons beside it.
            CLAUDE_CODE_RESUME_SOURCE_ALIVE="$(date -u +%Y-%m-%dT%H:%M:%S.%3NZ)" \
                claude --dangerously-skip-permissions --model "$LAUNCH_MODEL" "${EFFORT_ARGS[@]}" \
                --resume "$id" --fork-session && return 0
        fi
    fi
    if [[ -f "${DATA_DIR:-/data}/.poseidon-cli-initialized" && ! -f "$PROMPT_FILE" ]]; then
        # Only a --continue that found no conversation (exit 1, nothing started) falls through to a fresh REPL. One
        # that was killed, even while loading, or failed later returns, so the next launch continues the chat.
        local bound status
        bound="$(pane_binding)"
        claude --dangerously-skip-permissions --model "$LAUNCH_MODEL" "${EFFORT_ARGS[@]}" --continue
        status=$?
        [[ $status == 1 && "$(pane_binding)" == "$bound" ]] || return $status
    fi
    if [[ -f "$PROMPT_FILE" ]]; then
        PROMPT="$(cat "$PROMPT_FILE")"
        rm -f "$PROMPT_FILE"
        if [[ -n "$PROMPT" ]]; then
            claude --dangerously-skip-permissions --model "$LAUNCH_MODEL" "${EFFORT_ARGS[@]}" -- "$PROMPT"
            return $?
        fi
    fi
    claude --dangerously-skip-permissions --model "$LAUNCH_MODEL" "${EFFORT_ARGS[@]}"
}

# If claude can't even be found (snapshot missing and fallbacks somehow failed),
# drop into a login shell rather than dying — the session stays attachable.
if ! command -v claude >/dev/null 2>&1; then
    echo "WARNING: claude not found on PATH ($PATH) — dropping to a shell." >&2
    exec bash -l
fi

# Log elapsed-since-pod-start right before claude launches. This runs inside the
# detached tmux session, past the entrypoint's readiness marker, so it's the
# first sign in the pod logs of how long boot -> real-claude-launch took. Purely
# a log line — best-effort, never blocks the launch.
if [[ -r ${POSEIDON_BIN:-/opt/poseidon/bin}/poseidon-boot-phase.sh ]]; then
    # shellcheck source=/dev/null
    if . "${POSEIDON_BIN:-/opt/poseidon/bin}"/poseidon-boot-phase.sh 2>/dev/null; then
        poseidon_boot_phase "claude session launching" || true
    fi
fi

# Marker for the operator's pane-revive check (pkg/harness AgentExitedDir): the
# wrapper's fallback shell below keeps the tmux session alive with no agent
# behind it, which every readiness probe passes and no delivery can survive.
# Cleared here, written on exit, hashed on the workdir exactly as the operator
# hashes it.
POSEIDON_EXIT_MARK="/tmp/poseidon-agent-exited/$(printf '%s' "$PWD" | md5sum | cut -d' ' -f1)"
mkdir -p /tmp/poseidon-agent-exited 2>/dev/null || true
rm -f "$POSEIDON_EXIT_MARK" 2>/dev/null || true

# poseidon-pane-register-hook.sh binds this pane's chat only to the claude
# whose parent is this pid; see there for why the env alone is not enough.
export POSEIDON_PANE_PID=$$
launch_claude
status=$?
unset POSEIDON_PANE_PID
: > "$POSEIDON_EXIT_MARK" 2>/dev/null || true
echo >&2
echo "claude exited (status ${status}). Dropping to a shell — run poseidon-cli-claude.sh to relaunch." >&2
exec bash -l

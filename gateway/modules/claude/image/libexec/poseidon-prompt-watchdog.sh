#!/bin/bash
# Notification hook: answers a permission prompt that no human is going to
# answer, so an unattended cli vessel keeps working instead of blocking forever.
set -uo pipefail

GRACE="${POSEIDON_PROMPT_GRACE_SECONDS:-120}"
RELAYED_GRACE="${POSEIDON_PROMPT_RELAYED_GRACE_SECONDS:-1800}"
SESSION="${POSEIDON_TMUX_SESSION:-agent}"
LOG="${POSEIDON_PROMPT_WATCHDOG_LOG:-/data/.poseidon-prompt-watchdog.log}"
LOCK="/tmp/.poseidon-prompt-watchdog.${SESSION}.lock"
RELAYED="${POSEIDON_PERMISSION_RELAYED_MARKER:-/tmp/.poseidon-permission-relayed.${SESSION}}"
NUDGE="${POSEIDON_PROMPT_NUDGE:-That tool call needed approval and nobody approved it in time, so it was denied automatically. The denial covers that one call, not the task or the endpoint. If the step still matters, retry it once as a single plain command (no cd, no chaining, no redirection); the user can approve it on their dashboard. If that is denied too, tell the user what was blocked and why you need it, then continue with what does not need it.}"

log() { printf '%s %s\n' "$(date -Is)" "$*" >>"$LOG" 2>/dev/null || true; }
attended() { [[ -n "$(tmux list-clients -t "$SESSION" 2>/dev/null)" ]]; }
on_dialog() { grep -q 'Do you want to proceed' < <(tmux capture-pane -t "$SESSION" -p 2>/dev/null); }

payload="$(cat)"
[[ "$(jq -r '.notification_type // empty' <<<"$payload" 2>/dev/null)" == "permission_prompt" ]] || exit 0
tmux has-session -t "$SESSION" 2>/dev/null || exit 0

# The prompt already blocks the agent, so returning before the grace window
# keeps the hook runner free and lets a human answer normally in the meantime.
(
    mkdir "$LOCK" 2>/dev/null || exit 0
    trap 'rmdir "$LOCK" 2>/dev/null' EXIT
    started="$(date +%s)"
    sleep "$GRACE"

    if attended; then
        log "attended, leaving prompt for the human"
        exit 0
    fi

    # The relay hook writes the marker after this prompt fired, so an older one is a past prompt's.
    relayed_at="$(cat "$RELAYED" 2>/dev/null || echo 0)"
    if ((relayed_at >= started - 5)); then
        log "prompt relayed to the dashboard, waiting up to ${RELAYED_GRACE}s for an answer"
        while on_dialog && ! attended && (($(date +%s) - started < RELAYED_GRACE)); do
            sleep 5
        done
        if ! on_dialog; then
            log "prompt answered while waiting"
            exit 0
        fi
        if attended; then
            log "human attached while waiting, leaving prompt for them"
            exit 0
        fi
    fi

    dialog="$(tmux capture-pane -t "$SESSION" -p 2>/dev/null | sed -n '/Do you want to proceed/,/to cancel/p')"
    if [[ -z "$dialog" ]]; then
        log "no prompt on screen any more, nothing to answer"
        exit 0
    fi

    # Rejecting interrupts the turn rather than failing the one tool call, hence the nudge below.
    choice="$(grep -oE '[0-9]+\. No[[:space:]]*$' <<<"$dialog" | head -1 | cut -d. -f1)"
    if [[ -n "$choice" ]]; then
        tmux send-keys -t "$SESSION" "$choice"
        log "denied unattended prompt via option $choice"
    else
        tmux send-keys -t "$SESSION" Escape
        log "no plain No option; cancelled. Dialog was: $(tr '\n' '|' <<<"$dialog")"
    fi

    for _ in $(seq 1 15); do
        sleep 1
        on_dialog || break
    done
    if attended; then
        log "human attached before the nudge, leaving the turn to them"
        exit 0
    fi
    tmux send-keys -t "$SESSION" -l "$NUDGE"
    sleep 1
    tmux send-keys -t "$SESSION" Enter
    log "nudged the agent to continue"
) >/dev/null 2>&1 &

exit 0

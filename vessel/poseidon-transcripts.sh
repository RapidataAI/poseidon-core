#!/usr/bin/env bash
# poseidon-transcripts.sh snapshot|restore — archive this vessel's agent transcripts through the
# gateway (PUT /agent/transcripts), or unpack the archived chat this vessel was started to restore.
#   snapshot  every harness's turn-end hook; detaches at once and never fails the turn.
#   restore   entrypoint.sh, on a cli vessel's first boot, before any harness starts.
set -uo pipefail

DATA_DIR="${DATA_DIR:-/data}"
API="${POSEIDON_BIN:-/opt/poseidon/bin}/poseidon-api"
# What the last accepted upload held; an unchanged fingerprint skips the next one.
STATE="$DATA_DIR/.poseidon/transcripts-uploaded"
# Set for the pod's life once the gateway answers 404: the module is off or has no bucket.
OFF=/tmp/poseidon-transcripts-off
# shellcheck source=/dev/null
. "$(dirname "${BASH_SOURCE[0]}")"/poseidon-harness.sh

log() { echo "poseidon-transcripts: $*" >&2; }

api_ready() {
    [[ -n "${POSEIDON_GATEWAY_URL:-}" && -n "${POSEIDON_AUTH_TOKEN:-}" && -n "${POSEIDON_VESSEL_NAME:-}" ]]
}

# run_harness_restore <args...> runs this vessel's harness's `restore`; without one it fails quietly.
run_harness_restore() {
    local hdir
    hdir="$(poseidon_harness_dir "${POSEIDON_HARNESS:-}")" && [[ -x "$hdir/restore" ]] || return 1
    "$hdir/restore" "$@"
}

# sources prints, relative to DATA_DIR, every existing path the installed harnesses list as transcriptStores.
# A store added there that filter.go does not already know also goes in its forkStores, or forks drop it.
sources() {
    local pattern p
    while IFS= read -r pattern; do
        # Unquoted on purpose: a store may be a glob.
        # shellcheck disable=SC2086
        for p in "$DATA_DIR"/$pattern; do
            [[ -e "$p" ]] && printf '%s\n' "${p#"$DATA_DIR"/}"
        done
    done < <(poseidon_harness_paths transcriptStores)
}

snapshot_now() {
    exec 9>/tmp/poseidon-transcripts.lock
    flock -w 300 9 || return 0
    [[ -f "$OFF" ]] && return 0
    local src=() sum tmp code
    mapfile -t src < <(sources)
    ((${#src[@]})) || return 0
    sum="$(cd "$DATA_DIR" && find "${src[@]}" -type f -printf '%p %s %T@\n' 2>/dev/null | sort | md5sum | cut -d' ' -f1)"
    [[ "$sum" == "$(cat "$STATE" 2>/dev/null)" ]] && return 0
    tmp="$(mktemp /tmp/poseidon-transcripts.XXXXXX)" || return 0
    # A live transcript growing mid-read is exit 1 and still a usable archive.
    tar -C "$DATA_DIR" -czf "$tmp" --warning=no-file-changed --ignore-failed-read "${src[@]}" 2>/dev/null
    if (($? > 1)); then
        rm -f "$tmp"
        return 0
    fi
    code="$("$API" "/agent/transcripts?harness=${POSEIDON_HARNESS:-}" -T "$tmp" \
        -H 'Content-Type: application/gzip' --max-time 600 -o /dev/null -w '%{http_code}' 2>/dev/null)"
    rm -f "$tmp"
    case "$code" in
        204 | 413)
            [[ "$code" == 413 ]] && log "snapshot over the gateway's cap; skipped"
            mkdir -p "${STATE%/*}" && printf '%s' "$sum" >"$STATE"
            ;;
        404) : >"$OFF" ;;
        *) log "upload failed (HTTP ${code:-none}); the next turn retries" ;;
    esac
}

# restore_in_place puts every chat's transcripts back where the old disk held them, never over a file here;
# the disk then counts as booted, so each harness resumes its workdir's conversation and no prompt reruns.
restore_in_place() {
    # Without registry entries the chat streamer baselines each transcript at its end; with the old
    # ones it would relay every turn since the pane last registered into the chat again.
    # Listed first, because half a conversation is worse than its messages.
    if ! tar -tzf "$1" >/dev/null 2>&1 ||
        ! tar -C "$DATA_DIR" --skip-old-files --exclude=.poseidon-chat-stream.d -xzf "$1" 2>/dev/null; then
        log "restore: could not unpack this vessel's transcripts"
        return 1
    fi
    rm -f "$DATA_DIR/.poseidon-initial-prompt"
    # The booted marker makes boot pre skip its first-run seeding, so the harness redoes what it needs.
    run_harness_restore in-place || true
    touch "$DATA_DIR/.poseidon-cli-initialized" "$DATA_DIR/.poseidon-prompt-seeded"
    log "restored this vessel's transcripts in place"
}

# restore_scope is what the download whose headers are $1 holds: vessel, messages, or "" for one chat to fork.
restore_scope() { sed -n 's/^x-poseidon-restore-scope: *//Ip' "$1" | tr -d '\r'; }

# stage_salvage_prompt makes the chat's recorded messages the agent's first prompt, in place of the opening one.
stage_salvage_prompt() {
    [[ -s "$1" ]] && cp "$1" "$DATA_DIR/.poseidon-initial-prompt" || return 1
    touch "$DATA_DIR/.poseidon-prompt-seeded"
    log "restored the chat from its recorded messages"
}

# restore_from_messages asks for the chat's messages after its own conversation would not come back. An older
# gateway ignores the query and sends the archive again, so the scope decides.
restore_from_messages() {
    local code
    code="$("$API" "/agent/transcripts/restore?from=messages" -D "$1/headers" -o "$1/messages" --max-time 300 \
        -w '%{http_code}' 2>/dev/null)"
    [[ "$code" == 200 && "$(restore_scope "$1/headers")" == messages ]] && stage_salvage_prompt "$1/messages" && return 0
    log "restore: no recorded messages either (HTTP ${code:-none})"
    say_blank "Neither this chat's archived conversation nor its messages could be read, so its agent starts with no memory of it."
}

# say_blank tells the chat, not only the pod log, that its agent starts without an earlier conversation.
say_blank() {
    jq -n --arg text "$1" '{text: $text}' | "$API" /agent/chat/command -X POST -H 'Content-Type: application/json' \
        --data-binary @- --max-time 10 >/dev/null 2>&1 || true
}

# download fetches this vessel's restore into $1, again when the gateway fails or the archive arrives broken,
# and prints the last HTTP code; a broken archive prints 200, and unpacking it then falls back to the messages.
download() {
    local code="" try
    for try in 1 2 3; do
        ((try > 1)) && sleep "$((try * ${POSEIDON_RESTORE_RETRY_S:-2}))"
        code="$("$API" /agent/transcripts/restore -D "$1/headers" -o "$1/download" --max-time 900 -w '%{http_code}' 2>/dev/null)"
        case "$code" in
            200) [[ "$(restore_scope "$1/headers")" == messages ]] || tar -tzf "$1/download" >/dev/null 2>&1 || continue ;;
            5?? | 000 | "") continue ;;
        esac
        break
    done
    printf '%s' "$code"
}

# restore unpacks the snapshot the gateway names for this vessel: its own, put back in place, or
# another vessel's chat, marked as the base session's fork source, else that chat's recorded messages
# as the first prompt; nothing to restore is a 204.
restore() {
    api_ready || return 0
    local stage code key staged
    stage="$(mktemp -d "$DATA_DIR/.poseidon-restore.XXXXXX")" || return 0
    # shellcheck disable=SC2064 # expand now: $stage is local
    trap "rm -rf '$stage'" RETURN
    code="$(download "$stage")"
    case "$code" in
        200) ;;
        204 | 404) return 0 ;;
        *)
            log "restore failed (HTTP ${code:-none})"
            say_blank "The archive of earlier conversations could not be reached (HTTP ${code:-none}), so this chat's agent starts without any earlier conversation."
            return 0
            ;;
    esac
    case "$(restore_scope "$stage/headers")" in
        vessel)
            restore_in_place "$stage/download" || restore_from_messages "$stage"
            return 0
            ;;
        messages)
            stage_salvage_prompt "$stage/download"
            return 0
            ;;
    esac
    key="$(sed -n 's/^x-poseidon-restore-session-key: *//Ip' "$stage/headers" | tr -d '\r')"
    if ! { mkdir "$stage/x" && tar -C "$stage/x" -xzf "$stage/download"; }; then
        log "restore: bad archive"
        restore_from_messages "$stage"
        return 0
    fi
    if ! staged="$(run_harness_restore fork "$stage/x" "$key")"; then
        log "restore: harness ${POSEIDON_HARNESS:-} has no conversation for session '${key}'"
        restore_from_messages "$stage"
        return 0
    fi
    log "restored ${staged:-the conversation} for the first launch"
}

case "${1:-}" in
    snapshot)
        cat >/dev/null 2>&1 || true
        api_ready && [[ ! -f "$OFF" ]] || exit 0
        setsid nohup "${BASH_SOURCE[0]}" snapshot-now >/dev/null 2>&1 </dev/null &
        ;;
    snapshot-now) snapshot_now ;;
    restore) restore ;;
    *)
        echo "usage: poseidon-transcripts.sh snapshot|restore" >&2
        exit 2
        ;;
esac
exit 0

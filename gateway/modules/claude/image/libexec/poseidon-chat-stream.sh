#!/usr/bin/env bash
# Poseidon chat streamer (cli mode). Tails the cli agent's transcript(s) and
# relays each turn back to the gateway. Assistant turns go back to the chat channel they belong to (and
# the dashboard); human turns go to the dashboard transcript only, so a message
# someone types straight into the pod's tmux — which the dashboard's enqueue path
# never sees — still shows up in the chat instead of vanishing. The gateway dedupes
# the echo of a prompt it already recorded at enqueue time, so a dashboard-sent
# prompt never appears twice (see agentapi.HandleUserMessage).
#
# Why a tailer and not a Stop hook: vessels run the agent in tmux, so there is
# no pod-log event stream for the
# gateway to follow. The agent's transcript JSONL is the only structured record
# of what it said. Tailing it (rather than firing on Stop) lets each assistant
# message appear in chat as it lands mid-turn, matching the interactive feel.
#
# Single session vs. a shared vessel's extra chat:
#   - A single-session cli vessel runs one `claude` in /data/workspace; its transcripts carry no
#     session tag and the gateway resolves the thread from the vessel's own annotations.
#   - A shared vessel's extra chat runs in its own tmux session + dir (/data/sessions/<session-key>,
#     spawned by poseidon-ensure-session.sh); each relayed message carries that session key.
#
# Which transcripts: only those a pane's own claude registered through
# poseidon-pane-register-hook.sh (SessionStart) in $PANES_DIR, one entry per
# session key. Any other transcript under the projects dir — a `claude -p` from
# a Bash tool, a hook, a routine — is not the chat.
#
# Wiring:
#   - launched as a background daemon from entrypoint.sh, only when
#     POSEIDON_CHAT_STREAM=1 (the operator sets it for chat-spawned vessels and
#     for shared vessels).
#   - POSTs to ${POSEIDON_GATEWAY_URL}/agent/chat/stream with the same per-vessel
#     bearer auth as the other agent callbacks. The gateway only ever posts into
#     threads the vessel itself owns.
#
# Delivery: a per-file `tail -F` reader per registered transcript, plus
# `inotifywait -m` on the registry (images/which.golden guarantees it).
#
# Best-effort and self-healing: any single failure is swallowed so the daemon
# keeps running for the life of the pod; a failed POST is dropped (not retried
# forever) so one chat hiccup can't stall the whole stream.
set -uo pipefail

[[ "${POSEIDON_CHAT_STREAM:-}" == "1" ]] || exit 0
[[ -n "${POSEIDON_GATEWAY_URL:-}" && -n "${POSEIDON_AUTH_TOKEN:-}" && -n "${POSEIDON_VESSEL_NAME:-}" ]] || exit 0
command -v jq >/dev/null 2>&1 || exit 0
command -v curl >/dev/null 2>&1 || exit 0

DATA_DIR="${DATA_DIR:-/data}"
# Claude Code writes transcripts under <config>/projects/<cwd-slug>/<session>.jsonl.
# cli mode runs the bare CLI with CLAUDE_CONFIG_DIR pointed at the PVC (see
# poseidon-cli-claude.sh), falling back to $HOME/.claude otherwise.
PROJECTS_DIR="${CLAUDE_CONFIG_DIR:-$HOME/.claude}/projects"
# A shared vessel's extra chat sessions launch in $SESSIONS_DIR/<session-key> (see
# poseidon-ensure-session.sh); a transcript living in that dir's project slug is
# tagged with that key (see session_key_for_file). Anything else (notably the
# default /data/workspace) streams untagged.
SESSIONS_DIR="${DATA_DIR}/sessions"
# The project-dir slug prefix a per-chat session's transcripts sit under:
# Claude Code slugifies a session's cwd into its project dir name by mapping
# every non-alphanumeric byte to '-', so $SESSIONS_DIR/<key>
# becomes <this prefix><key>.
SESSIONS_SLUG_PREFIX="$(printf '%s/' "$SESSIONS_DIR" | sed 's|[^a-zA-Z0-9]|-|g')"
# One offset file per transcript: each has its own background reader, and a
# shared file would race.
STATE_DIR="${DATA_DIR}/.poseidon-chat-stream.d"
# Assistant turns and, with role "user", turns typed into the pane (dashboard transcript only).
ENDPOINT="${POSEIDON_GATEWAY_URL%/}/agent/chat/stream"
# What a slash command printed, recorded as a system note: it is neither side's turn.
COMMAND_ENDPOINT="${POSEIDON_GATEWAY_URL%/}/agent/chat/command"

# Record uuids poseidon-cli-claude.sh found in a fork's or rewind's source transcript.
INHERITED="${STATE_DIR}/inherited"

# The pod's stderr is recorded as errors: only warn writes there.
log() { echo "poseidon-chat-stream: $*"; }
warn() { echo "poseidon-chat-stream: $*" >&2; }

# One file per session key, "<transcript>\t<baseline line>\t<key>", written
# atomically by poseidon-pane-register-hook.sh.
PANES_DIR="${STATE_DIR}/panes"

# pane_entries prints every registered "<transcript>\t<baseline>\t<key>".
pane_entries() {
  local e
  for e in "$PANES_DIR"/*; do
    [[ -f "$e" && "$e" != *.tmp.* ]] || continue
    head -n 1 "$e" 2>/dev/null
  done
}

# seed_panes covers a registry never written (a PVC from before the hook): each
# pane's project dir gets its newest transcript, baselined at its end, until that
# pane's next SessionStart replaces it.
seed_panes() {
  compgen -G "$PANES_DIR/*" >/dev/null && return 0
  mkdir -p "$PANES_DIR" 2>/dev/null || return 0
  local d f key ws_slug
  ws_slug="$(printf '%s' "$DATA_DIR/workspace" | sed 's|[^a-zA-Z0-9]|-|g')"
  for d in "$PROJECTS_DIR/$ws_slug" "$PROJECTS_DIR/$SESSIONS_SLUG_PREFIX"*; do
    [[ -d "$d" ]] || continue
    f="$(find "$d" -maxdepth 1 -type f -name '*.jsonl' -printf '%T@ %p\n' 2>/dev/null \
      | sort -rn | head -n 1 | cut -d' ' -f2-)"
    [[ -n "$f" ]] || continue
    key="$(session_key_for_file "$f")"
    printf '%s\t%s\t%s\n' "$f" "$(line_count "$f")" "$key" \
      > "$PANES_DIR/$(printf '%s' "$key" | md5sum | cut -d' ' -f1)"
    log "seeded ${key:-base} with $(basename "$f")"
  done
}

# line_count prints the number of newline-terminated lines in a file. A line
# being mid-written (no trailing newline yet) is deliberately not counted, so we
# never parse a half-flushed JSON record.
line_count() {
  [[ -f "$1" ]] || { echo 0; return 0; }
  wc -l < "$1" 2>/dev/null | tr -d ' ' || echo 0
}

# session_key_for_file reads a per-chat session's key off its project-dir slug
# (Claude Code maps every non-alphanumeric byte of the cwd to '-', so a public
# id's `cht_` comes back as `cht-`). Only seed_panes uses it; a registered
# transcript carries its key in its entry.
session_key_for_file() {
  local slug="${1#"$PROJECTS_DIR"/}"
  slug="${slug%%/*}"
  case "$slug" in
    "$SESSIONS_SLUG_PREFIX"?*) slug="${slug#"$SESSIONS_SLUG_PREFIX"}" ;;
    *) echo ""; return ;;
  esac
  [[ "$slug" =~ ^cht-[0-9A-Za-z]{14}$ ]] && slug="cht_${slug#cht-}"
  printf '%s\n' "$slug"
}

# post_body relays one already-built JSON body to a gateway endpoint. --retry
# papers over a transient gateway blip; a hard failure is dropped (return 0)
# rather than stalling the stream — including a 404 from a gateway that predates
# the user endpoint, which simply means the line isn't relayed.
post_body() {
  local body="$1" endpoint="${2:-$ENDPOINT}"
  curl -sf -m 15 --retry 2 --retry-delay 1 -X POST "$endpoint" \
    -H "Authorization: Bearer ${POSEIDON_AUTH_TOKEN}" \
    -H "X-Poseidon-Vessel: ${POSEIDON_VESSEL_NAME}" \
    -H "Content-Type: application/json" \
    -d "$body" >/dev/null 2>&1 \
    || warn "POST dropped (gateway unreachable)"
}

# CLASSIFY_JQ turns one raw JSONL record into "<role>\t<POST body>", or nothing
# for a record we don't relay. It does the whole reduction in ONE pass —
# classification, the drop rules, and building the wire payload — because this
# runs per transcript record on a live session: the previous split across
# classify + two field reads + a usage read + a body build cost five jq processes
# per message, and the script was measured burning 55% of a core steadily,
# falling permanently behind the transcript it is supposed to mirror. That lag IS
# the dashboard-vs-terminal desync.
#
# The reduction, unchanged in meaning:
#   - sidechain (subagent) and meta records are skipped, so Task fan-outs and
#     Claude's own bookkeeping never reach a thread;
#   - assistant: concatenated text blocks plus the turn's token usage (the input
#     side is the context-window fill at this point in the chat; omitted when the
#     record reports none);
#   - user: content is a plain string (a typed prompt) or an array whose text
#     blocks we join (a tool_result-only turn joins to "" and is dropped);
#   - whitespace-only payloads are dropped, trimming only to test emptiness so
#     internal spacing survives into the message;
#   - user records that aren't a human chat turn are dropped by opening marker —
#     slash-command expansions, the interrupt markers Claude writes as user
#     content, and the harness-injected background-task and system-reminder
#     blocks. A genuine typed message never opens with any of these.
#   - a compaction relays only its compact_boundary, as a "command" carrying
#     trigger and preTokens; the gateway turns it into a one-line notice and the
#     summary record (isCompactSummary) is dropped;
#   - what a local slash command PRINTED is relayed, as role "command": the
#     dashboard can send /context and /compact but their output never reaches an
#     assistant turn, so dropping it (as this did) left the sender staring at
#     silence. The payload is unwrapped from its <local-command-stdout> tags and
#     stripped of the SGR escapes the TUI colours it with; "(no content)" and
#     empty output relay nothing. Claude writes the record as `system`/
#     `local_command` for some commands and as a plain `user` record for others,
#     hence the type-agnostic read. The <command-name> record that precedes it
#     stays dropped — the dashboard already recorded the command as the sender's
#     own turn at enqueue time;
#   - the "No response requested." Claude inserts as a <synthetic> assistant turn
#     when it resumes a conversation that ended on a user turn is dropped.
#
# Each line is role, uuid ("-" when none) and body. Splitting on a tab is safe:
# the body is compact JSON, so any tab or newline inside the text is escaped as
# \t / \n and cannot appear literally.
# shellcheck disable=SC2016  # a jq program, not a shell string
CLASSIFY_JQ='
  def noise: . as $t
    | ["<command-", "<local-command", "[Request interrupted",
       "<task-notification", "<system-reminder"]
    | any(. as $p | $t | startswith($p));
  def rawtext_parts: (.message.content // []) | if type == "array" then map(select(.type == "text") | .text) | join("") else . end;
  def rawtext: if .type == "system" then (.content // "")
               else (.message.content // "") | if type == "string" then . else "" end end;
  def stdout_payload:
    ltrimstr("<local-command-stdout>") | rtrimstr("</local-command-stdout>")
    | gsub("\u001b\\[[0-9;?]*[a-zA-Z]"; "")
    | gsub("^[ \t\n\r]+|[ \t\n\r]+$"; "");
  select(.isSidechain != true and .isCompactSummary != true)
  | if (.type == "system" and .subtype == "compact_boundary") then
      {role: "command", uuid: (.uuid // ""), text: (.content // "Conversation compacted"), usage: null,
       compaction: {trigger: (.compactMetadata.trigger // "auto"), preTokens: (.compactMetadata.preTokens // 0)}}
    elif (rawtext | startswith("<local-command-stdout>")) then
      (rawtext | stdout_payload) as $out
      | if $out == "" or $out == "(no content)" then empty
        else {role: "command", uuid: (.uuid // ""), text: $out, usage: null} end
    elif .type == "assistant" and .message.model == "<synthetic>" and rawtext_parts == "No response requested." then
      empty
    elif .type == "assistant" then
      {role: "assistant",
       uuid: (.uuid // ""),
       text: ((.message.content // []) | map(select(.type == "text") | .text) | join("\n")),
       usage: (.message.usage
         | if . == null then null
           else {input: (.input_tokens // 0),
                 output: (.output_tokens // 0),
                 cacheRead: (.cache_read_input_tokens // 0),
                 cacheCreation: (.cache_creation_input_tokens // 0)}
           end)}
    elif (.type == "user" and (.isMeta // false) == false) then
      (.message.content) as $c
      | {role: "user",
         uuid: (.uuid // ""),
         text: (if ($c | type) == "string" then $c
                else ($c | map(select(.type? == "text") | .text) | join("\n")) end),
         usage: null}
    else empty end
  | select((.text | gsub("^[ \t\n\r]+|[ \t\n\r]+$"; "")) != "")
  | select(.role != "user" or ((.text | noise) | not))
  | .role + "\t" + (if .uuid == "" then "-" else .uuid end) + "\t" + (({text: .text}
      + (if .role == "user" then {role: "user"} else {} end)
      + (if $key == "" then {} else {sessionKey: $key} end)
      + (if .uuid == "" then {} else {uuid: .uuid} end)
      + (if .usage == null then {} else {usage: .usage} end)
      + (if .compaction == null then {} else {compaction: .compaction} end)) | tojson)
'

# relay_line turns one raw JSONL record into a POST (or nothing): a turn to the chat stream, command output
# to the command endpoint.
relay_line() {
  local line="$1" tag="${2:-}" out role uuid body
  [[ -n "$line" ]] || return 0
  out="$(printf '%s' "$line" | jq -r --arg key "$tag" "$CLASSIFY_JQ" 2>/dev/null)"
  [[ -n "$out" ]] || return 0
  IFS=$'\t' read -r role uuid body <<<"$out"
  [[ -n "$body" ]] || return 0
  # A forked launch copies its source's records into the new transcript; the chat already has them.
  [[ "$uuid" != - && -s "$INHERITED" ]] && grep -qxF -- "$uuid" "$INHERITED" && return 0
  case "$role" in
    command) post_body "$body" "$COMMAND_ENDPOINT" ;;
    *) post_body "$body" "$ENDPOINT" ;;
  esac
}

# FOLLOWED maps a transcript to its live reader's pid: a rescan must never spawn
# a second reader (it would double-post), and an unregistered one gets reaped.
declare -A FOLLOWED=()

# state_path_for maps a transcript path to its per-file offset file. md5 of the
# path keeps the name filesystem-safe and stable across runs (so resume works).
state_path_for() {
  printf '%s/%s' "$STATE_DIR" "$(printf '%s' "$1" | md5sum | cut -d' ' -f1)"
}

# compute_start resolves the line to begin following from: a persisted per-file
# offset wins (true resume), else the registry entry's baseline (the
# transcript's length when its pane registered it).
compute_start() {
  local f="$1" dflt="$2" stfile v
  stfile="$(state_path_for "$f")"
  if [[ -f "$stfile" ]]; then
    v="$(cat "$stfile" 2>/dev/null)"
  else
    v="$dflt"
  fi
  [[ "$v" =~ ^[0-9]+$ ]] || v=0
  printf '%s' "$v"
}

# follow_file is one transcript's reader, run as a background process. `tail -F`
# emits appended bytes the instant Claude flushes them and survives the file
# being rotated/recreated; piping into `while IFS= read` is what buffers a
# half-written record — `read` blocks until the terminating newline arrives, so
# we never hand a partial JSON line to the parser. Each relayed line bumps the
# persisted offset *first*, so a crash reprocesses at most the in-flight line.
follow_file() {
  local f="$1" start="$2" tag="$3"
  local stfile cur line
  stfile="$(state_path_for "$f")"
  cur="$start"
  tail -n "+$((start + 1))" -F "$f" 2>/dev/null | while IFS= read -r line; do
    cur=$((cur + 1))
    printf '%s\n' "$cur" > "${stfile}.tmp" 2>/dev/null && mv -f "${stfile}.tmp" "$stfile" 2>/dev/null
    relay_line "$line" "$tag"
  done
}

# spawn_reader starts at most one follow_file per transcript.
spawn_reader() {
  local f="$1" start="$2" tag="$3"
  [[ -n "${FOLLOWED["$f"]+set}" ]] && return 0
  follow_file "$f" "$start" "$tag" &
  FOLLOWED["$f"]=$!
  log "following $(basename "$f") for ${tag:-base} from line $start"
}

# reap_reader stops a reader: its subshell plus the tail and read loop under it.
reap_reader() {
  local f="$1" pid="${FOLLOWED["$1"]:-}"
  unset 'FOLLOWED[$f]'
  [[ -n "$pid" ]] || return 0
  # SIGPIPE, not SIGTERM: bash prints "Terminated" to stderr for a pipeline member a TERM kills.
  pkill -PIPE -P "$pid" 2>/dev/null
  kill "$pid" 2>/dev/null
  log "stopped following $(basename "$f")"
}

# reconcile makes the live readers exactly the registered transcripts.
reconcile() {
  local path base key f
  local -A want=()
  while IFS=$'\t' read -r path base key; do
    [[ "$path" == /* ]] || continue
    [[ "$base" =~ ^[0-9]+$ ]] || base=0
    want["$path"]=1
    [[ -n "${FOLLOWED["$path"]+set}" ]] && continue
    spawn_reader "$path" "$(compute_start "$path" "$base")" "$key"
  done < <(pane_entries)
  for f in "${!FOLLOWED[@]}"; do
    [[ -n "${want["$f"]+set}" ]] || reap_reader "$f"
  done
}

run_follow() {
  mkdir -p "$PROJECTS_DIR" "$STATE_DIR" 2>/dev/null
  seed_panes
  mkdir -p "$PANES_DIR" 2>/dev/null
  reconcile
  log "follow mode: ${#FOLLOWED[@]} transcript(s) registered"

  # inotifywait's status lines flow through the pipe too, so "Watches
  # established." itself reconciles and closes the pre-watch race; the 30s read
  # timeout backstops a lost event.
  while true; do
    reconcile
    while true; do
      rc=0
      IFS= read -r -t 30 _line || rc=$?
      if (( rc == 0 || rc > 128 )); then
        reconcile
        continue
      fi
      break # EOF: inotifywait exited
    done < <(inotifywait -m -e create -e moved_to -e close_write -e delete "$PANES_DIR" 2>&1)
    warn "inotifywait exited; reconciling and restarting in 1s"
    sleep 1
  done
}

run_follow

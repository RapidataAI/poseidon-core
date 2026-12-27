#!/usr/bin/env bash
# SessionStart hook (Claude Code): binds a pane's chat to the transcript its
# claude is writing, so poseidon-chat-stream.sh relays that file and no other.
# Fires on startup, --continue/resume, /clear and compact; each re-binds.
#
# Only the claude poseidon-cli-claude.sh launched may register. The wrapper
# exports POSEIDON_PANE_PID=$$, but every process the pane's claude spawns (a
# `claude -p` in its Bash tool, a hook's fork) inherits it, so we also require
# the claude running this hook to be the wrapper's own child.
set -uo pipefail

pane_pid="${POSEIDON_PANE_PID:-}"
[[ "$pane_pid" =~ ^[0-9]+$ ]] || exit 0
command -v jq >/dev/null 2>&1 || exit 0
PROC="${POSEIDON_PROC_DIR:-/proc}"

# comm (field 2) may hold spaces, so fields are counted after its closing paren.
ppid_of() {
  local st
  st="$(cat "$PROC/$1/stat" 2>/dev/null)" || return 0
  st="${st##*) }"
  printf '%s\n' "${st#* }" | cut -d' ' -f1
}

is_shell() {
  case "$(cat "$PROC/$1/comm" 2>/dev/null)" in
    sh | bash | dash | env | timeout) return 0 ;;
  esac
  return 1
}

# Skip the shells between the hook and the claude that fired it, then the
# shells between that claude and the wrapper; any other process is a nested claude.
p="${POSEIDON_HOOK_PPID:-$PPID}"
for _ in 1 2 3 4 5; do is_shell "$p" || break; p="$(ppid_of "$p")"; done
for _ in 1 2 3 4 5 6; do
  [[ "$p" =~ ^[0-9]+$ ]] || exit 0
  p="$(ppid_of "$p")"
  [[ "$p" == "$pane_pid" ]] && break
  is_shell "$p" || exit 0
done
[[ "$p" == "$pane_pid" ]] || exit 0

payload="$(cat)"
transcript="$(jq -r '.transcript_path // ""' <<<"$payload" 2>/dev/null)"
[[ "$transcript" == /* ]] || exit 0

key="${POSEIDON_SESSION_KEY:-}"
dir="${DATA_DIR:-/data}/.poseidon-chat-stream.d/panes"
mkdir -p "$dir" 2>/dev/null || exit 0
entry="$dir/$(printf '%s' "$key" | md5sum | cut -d' ' -f1)"
# What is already on disk is history; the streamer starts after it unless it
# holds its own offset for this file.
baseline="$(wc -l <"$transcript" 2>/dev/null | tr -d ' ')"
[[ "$baseline" =~ ^[0-9]+$ ]] || baseline=0
printf '%s\t%s\t%s\n' "$transcript" "$baseline" "$key" >"$entry.tmp.$$" 2>/dev/null \
  && mv -f "$entry.tmp.$$" "$entry" 2>/dev/null
rm -f "$entry.tmp.$$" 2>/dev/null
exit 0

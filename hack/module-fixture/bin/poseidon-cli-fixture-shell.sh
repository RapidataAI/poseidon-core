#!/usr/bin/env bash
# The fixture harness's wrapper: the base session with no args, a chat's with its workdir. Its pane resumes the
# workdir's conversation, records the model it runs, and leaves the exit mark core revives a dead pane by.
wd="${1:-${DATA_DIR:-/data}/workspace}"
{ mkdir -p "$wd" && cd "$wd"; } 2>/dev/null || true
printf '%s' "${POSEIDON_MODEL:-fixture}" >"$wd/.poseidon-model-active" 2>/dev/null
mark="/tmp/poseidon-agent-exited/$(printf '%s' "$wd" | md5sum | cut -d' ' -f1)"
rm -f "$mark"
fixture-cli chat "$wd"
mkdir -p "${mark%/*}" && touch "$mark"

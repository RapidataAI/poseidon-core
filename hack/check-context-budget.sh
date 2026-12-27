#!/usr/bin/env bash
# Caps the repo-root AGENTS.md: what a session loads to work on POSEIDON ITSELF, on
# every turn. Over budget, move a section into docs/design/ and leave a one-line pointer.
#
# A vessel's always-loaded context is capped per pack instead (pkg/packs AlwaysLoadedCap,
# enforced by `go test ./pkg/packs`). CLAUDE.md is a symlink to AGENTS.md, so one number.
# Budgets are in characters (~4 chars/token, close enough for a tripwire).
set -euo pipefail

cd "$(dirname "$0")/.."

REPO_FILE="AGENTS.md"
REPO_BUDGET=40000   # ~10k tokens — what a Poseidon-repo session loads

fail=0

check() {
    local file="$1" budget="$2" label="$3" size
    size=$(wc -c < "$file" | tr -d ' ')
    local pct=$((100 * size / budget))
    if [ "$size" -gt "$budget" ]; then
        echo "FAIL: $label is ${size} chars (~$((size / 4)) tokens), over the ${budget} budget."
        echo "      Every session pays this on every turn. Move a section into docs/design/"
        echo "      and leave a one-line pointer, or raise the budget with a reason in the"
        echo "      commit message."
        fail=1
    else
        echo "OK: $label ${size}/${budget} chars (${pct}% of budget, ~$((size / 4)) tokens)"
    fi
}

check "$REPO_FILE" "$REPO_BUDGET" "repo context ($REPO_FILE)"

exit "$fail"

#!/usr/bin/env bash
set -euo pipefail

# Fails when a non-merge commit in <base>..<head> lacks "Signed-off-by:" for its author (CONTRIBUTING.md#dco).
# Authors in DCO_EXEMPT_AUTHORS (comma-separated emails) and GitHub App bots are exempt.

base=${1:?usage: check-dco.sh <base> <head>}
head=${2:?usage: check-dco.sh <base> <head>}
IFS=',' read -r -a exempt <<<"${DCO_EXEMPT_AUTHORS:-}"

shas=$(git rev-list --no-merges "$base..$head")
missing=0
while IFS= read -r sha; do
  [[ -n "$sha" ]] || continue
  email=$(git log -1 --format='%ae' "$sha")
  [[ "$email" == *"[bot]@users.noreply.github.com" ]] && continue
  skip=0
  for e in "${exempt[@]}"; do
    [[ -n "${e// /}" && "${email,,}" == "$(echo "$e" | tr -d ' ' | tr '[:upper:]' '[:lower:]')" ]] && skip=1
  done
  ((skip)) && continue
  if ! grep -qiF "<$email>" <<<"$(git log -1 --format='%(trailers:key=Signed-off-by,valueonly)' "$sha")"; then
    echo "::error::commit ${sha:0:12} by <$email> has no matching Signed-off-by (git commit -s)"
    missing=1
  fi
done <<<"$shas"

((missing)) && exit 1
echo "dco: every commit is signed off"

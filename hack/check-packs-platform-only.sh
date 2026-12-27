#!/usr/bin/env bash
# Only the platform pack and module packs live in git; org and user packs live in the gateway's pack
# store (edit them in Settings › What sessions get).
set -euo pipefail

cd "$(dirname "$0")/.."

tracked=$(git ls-files packs | grep -vE '^packs/(platform|modules)/' || true)
if [[ -n "$tracked" ]]; then
    echo "FAIL: only packs/platform and packs/modules belong in git; these live in the pack store:"
    while read -r f; do echo "      $f"; done <<<"$tracked"
    echo "      Edit them in Settings › What sessions get instead."
    exit 1
fi
echo "packs-platform-only: OK"

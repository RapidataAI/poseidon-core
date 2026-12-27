#!/usr/bin/env bash
# Every command in the golden files must resolve on the agent's PATH, in both a login shell (tmux) and a plain
# one (hooks). Usage: images/check-which.sh <image> <golden>... (images/which.golden, then the org image's own).
set -euo pipefail

cd "$(dirname "$0")/.."
usage="usage: images/check-which.sh <image> <golden>..."
image=${1:?$usage}
shift
(($#)) || { echo "$usage" >&2; exit 2; }
want=$(cat "$@")

# shellcheck disable=SC2016 # expanded inside the image's shell
probe='missing=0; while read -r n; do [ -z "$n" ] || command -v "$n" >/dev/null || { echo "      $n"; missing=1; }; done; exit $missing'
status=0
for shell in "bash -c" "bash -lc"; do
    # shellcheck disable=SC2086 # $shell is two words by design
    if ! out=$(docker run --rm -i --entrypoint "" "$image" $shell "$probe" <<<"$want"); then
        echo "FAIL: not on PATH in \`$shell\` for $image:"
        echo "$out"
        status=1
    fi
done
[[ $status -eq 0 ]] && echo "vessel-which: OK ($(grep -c . <<<"$want") commands from $*, $image)"
exit $status

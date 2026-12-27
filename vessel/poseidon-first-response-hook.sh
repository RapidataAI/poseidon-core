#!/usr/bin/env bash
# Stop hook: logs TIME-TO-FIRST-RESPONSE once per pod — the elapsed time from
# pod start (persisted by entrypoint.sh) to the agent's first completed
# assistant turn. Pairs with the entrypoint's [boot +N.NNNs] phase markers so
# the full boot -> first-token path is grep-able in pod logs; today only the
# boot -> readiness portion is instrumented, leaving the ~2 min after it (prime,
# real agent launch, first token) able to regress silently.
#
# Self-gating: an atomic noclobber create means exactly one Stop across the
# pod's lifetime logs the marker. Best-effort — any failure exits 0 so the
# session is never affected.
set -uo pipefail

SENTINEL="/tmp/.poseidon-first-response-logged"
# noclobber makes the redirect fail (non-zero) if the sentinel already exists,
# so only the first Stop wins the race and logs.
( set -o noclobber; : > "$SENTINEL" ) 2>/dev/null || exit 0

# shellcheck source=/dev/null
. "${POSEIDON_BIN:-/opt/poseidon/bin}"/poseidon-boot-phase.sh 2>/dev/null || exit 0
poseidon_boot_phase "TIME-TO-FIRST-RESPONSE"
exit 0

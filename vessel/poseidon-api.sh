#!/usr/bin/env bash
# poseidon-api PATH [curl args...] — call this vessel's gateway (/agent/*, /dump/*)
# as the vessel. Prepends the gateway URL and adds the two auth headers every
# agent endpoint requires; everything after PATH is handed to curl unchanged, so
# -X, -F, --data-binary @-, -H "Content-Type: …" and -w work as with plain curl.
# HTTP >= 400 exits non-zero but still prints the body, which carries the reason.
set -euo pipefail

if [[ $# -lt 1 || "$1" != /* ]]; then
    echo "usage: poseidon-api /agent/<endpoint>[?query] [curl args...]" >&2
    exit 2
fi
: "${POSEIDON_GATEWAY_URL:?POSEIDON_GATEWAY_URL is not set}"
: "${POSEIDON_AUTH_TOKEN:?POSEIDON_AUTH_TOKEN is not set}"
: "${POSEIDON_VESSEL_NAME:?POSEIDON_VESSEL_NAME is not set}"

path=$1
shift
# The session header lets the gateway post what a call changed into this chat.
session=()
[[ -n "${POSEIDON_SESSION_KEY:-}" ]] && session=(-H "X-Poseidon-Session: ${POSEIDON_SESSION_KEY}")
exec curl -sS --fail-with-body \
    -H "Authorization: Bearer ${POSEIDON_AUTH_TOKEN}" \
    -H "X-Poseidon-Vessel: ${POSEIDON_VESSEL_NAME}" \
    "${session[@]}" \
    "${POSEIDON_GATEWAY_URL%/}${path}" "$@"

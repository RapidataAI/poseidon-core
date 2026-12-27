#!/usr/bin/env bash
# Watch /data usage and auto-grow the session PVC via /agent/resize before ENOSPC can crash the harness.
# Steps 4Gi -> 20Gi -> 50Gi to stay within GCE Hyperdisk's 2-resizes-per-4h budget.
set -uo pipefail

DATA_DIR="${DATA_DIR:-/data}"
INTERVAL="${POSEIDON_DISK_WATCH_INTERVAL:-30}"
THRESHOLD_PCT="${POSEIDON_DISK_WATCH_THRESHOLD_PCT:-75}"
MIN_AVAIL_KB="${POSEIDON_DISK_WATCH_MIN_AVAIL_KB:-524288}"
MAX_GI=50

[[ -n "${POSEIDON_GATEWAY_URL:-}" && -n "${POSEIDON_AUTH_TOKEN:-}" && -n "${POSEIDON_VESSEL_NAME:-}" ]] || exit 0
command -v curl >/dev/null 2>&1 || exit 0

last_requested=0

next_target_gi() {
    local current="$1"
    if (( current < 20 )); then
        echo 20
    elif (( current < MAX_GI )); then
        echo "$MAX_GI"
    else
        echo 0
    fi
}

check_and_grow() {
    local line total_kb avail_kb pct_str pct current_gi target_gi status_json requested_gi
    line="$(df -Pk "$DATA_DIR" 2>/dev/null | awk 'NR==2 {print $2, $4, $5}')" || return 0
    read -r total_kb avail_kb pct_str <<<"$line"
    pct="${pct_str%%%}"
    [[ "$total_kb" =~ ^[0-9]+$ && "$avail_kb" =~ ^[0-9]+$ && "$pct" =~ ^[0-9]+$ ]] || return 0

    if (( pct < THRESHOLD_PCT && avail_kb >= MIN_AVAIL_KB )); then
        return 0
    fi

    current_gi=$(( (total_kb + 524288) / 1048576 ))
    (( current_gi < 1 )) && current_gi=1
    target_gi="$(next_target_gi "$current_gi")"
    (( target_gi == 0 )) && return 0
    (( target_gi <= last_requested )) && return 0

    status_json="$(curl -fsS --max-time 5 \
        -H "Authorization: Bearer ${POSEIDON_AUTH_TOKEN}" \
        -H "X-Poseidon-Vessel: ${POSEIDON_VESSEL_NAME}" \
        "${POSEIDON_GATEWAY_URL%/}/agent/resize" 2>/dev/null || true)"
    if [[ -n "$status_json" ]] && command -v jq >/dev/null 2>&1; then
        requested_gi="$(jq -r '.requested_gi // 0' <<<"$status_json" 2>/dev/null || echo 0)"
        if [[ "$requested_gi" =~ ^[0-9]+$ ]] && (( requested_gi >= target_gi )); then
            last_requested="$requested_gi"
            return 0
        fi
    fi

    echo "INFO: /data at ${pct}% (${avail_kb} KiB free, ~${current_gi}Gi); requesting resize to ${target_gi}Gi"
    if curl -fsS --max-time 10 -X POST \
        -H "Authorization: Bearer ${POSEIDON_AUTH_TOKEN}" \
        -H "X-Poseidon-Vessel: ${POSEIDON_VESSEL_NAME}" \
        -H "Content-Type: application/json" \
        -d "{\"size_gi\":${target_gi}}" \
        "${POSEIDON_GATEWAY_URL%/}/agent/resize" >/dev/null 2>&1; then
        last_requested="$target_gi"
    fi
}

while true; do
    check_and_grow
    sleep "$INTERVAL"
done

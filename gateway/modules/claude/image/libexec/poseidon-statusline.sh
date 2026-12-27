#!/usr/bin/env bash
# Claude Code status line: shows the account's 5-hour and weekly usage, and leaves rate_limits in
# a file the activity hook's Stop report forwards, the only way the gateway learns the owner's connected account's usage.
set -uo pipefail
out="${POSEIDON_RATE_LIMITS_FILE:-/run/poseidon/rate-limits.json}"
limits="$(jq -c '.rate_limits // empty | {five_hour, seven_day} | with_entries(select(.value != null))
  | select(length > 0)' 2>/dev/null || true)"
[[ -n "$limits" ]] || exit 0
mkdir -p "$(dirname "$out")" 2>/dev/null && printf '%s\n' "$limits" > "$out.tmp" && mv -f "$out.tmp" "$out"
printf '%s' "$limits" | jq -r '[(.five_hour.used_percentage // empty | "5h \(floor)%"),
  (.seven_day.used_percentage // empty | "week \(floor)%")] | join(" · ")' 2>/dev/null || true
exit 0

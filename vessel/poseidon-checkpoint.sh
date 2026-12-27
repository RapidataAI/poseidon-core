#!/usr/bin/env bash
# Poseidon preStop checkpoint. Runs when the kubelet is about to terminate the
# agent pod (node drain from a maintenance auto-upgrade, autoscaler scale-down,
# preemption, or an idle-sleep). The workspace and the agent's conversation both
# live on the PVC, which re-attaches to the recreated pod, so recovery needs no
# copy-out here — the operator's auto-resume relaunches the wrapper, which resumes
# off that PVC. This hook lets the in-flight turn reach a clean boundary first:
# signal the agent's process so it finalizes its session transcript before
# SIGKILL, giving that resume as much context as possible. Then it pushes the
# owner's memory, the one thing on the PVC that must outlive the session.
#
# Best-effort by construction: always exits 0, and its wait is bounded well
# under terminationGracePeriodSeconds so a slow flush never eats into the
# kubelet's own SIGTERM->SIGKILL window for the rest of the pod (dind, ttyd).
set -uo pipefail

# tmux runs the agent in its own process tree, so the kubelet's SIGTERM to PID 1 never reaches it: signal
# the harness's processName (harness.json) directly, then wait up to ~10s for it to flush its transcript.
# shellcheck source=/dev/null
. "${POSEIDON_BIN:-/opt/poseidon/bin}"/poseidon-harness.sh
proc="$(poseidon_harness_field "${POSEIDON_HARNESS:-}" processName 2>/dev/null || true)"
if [[ -n "$proc" ]] && command -v pkill >/dev/null 2>&1; then
  pkill -TERM -x "$proc" 2>/dev/null || true
  if command -v pgrep >/dev/null 2>&1; then
    for _ in $(seq 1 20); do
      pgrep -x "$proc" >/dev/null 2>&1 || break
      sleep 0.5
    done
  else
    sleep 2
  fi
fi

# Memory written since the last Stop-hook sync would otherwise die with the PVC when the
# session is deleted while asleep. Runs after the agent exits, so its final writes are in.
if [[ "${POSEIDON_DISABLE_USER_MEMORY:-0}" != "1" ]] && [[ -x ${POSEIDON_BIN:-/opt/poseidon/bin}/poseidon-init ]]; then
  timeout 30 "${POSEIDON_BIN:-/opt/poseidon/bin}"/poseidon-init memory --wait >/dev/null 2>&1 || true
fi

exit 0

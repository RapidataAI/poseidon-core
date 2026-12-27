#!/bin/sh
# Entrypoint of the gvisor dind sidecar (Alpine): runs dockerd ("$@", --iptables=false) with runc wrapped, then
# routes what its containers send out of the pod: TCP and DNS through poseidon-dind-net, the rest by SNAT.
set -eu
: "${POD_IP:?}"
bin=$(dirname "$0")

mkdir -p /run/poseidon-dind
ln -sf "$bin/poseidon-dind-runc.sh" /run/poseidon-dind/runc
# gVisor's cgroup v1 memory controller has no memory.oom_control, so containerd's shim logs an error on
# every container start that no dockerd or containerd setting avoids; only that line is dropped.
fifo=/run/poseidon-dind/dockerd.stderr
rm -f "$fifo"
mkfifo "$fifo"
while IFS= read -r line; do
  case $line in *'msg="add cg to OOM monitor"'*) ;; *) printf '%s\n' "$line" >&2 ;; esac
done <"$fifo" &
PATH=/run/poseidon-dind:$PATH "$@" 2>"$fifo" &
dockerd=$!
trap 'kill -TERM "$dockerd" 2>/dev/null || :' TERM INT

until ip link show docker0 >/dev/null 2>&1; do
  kill -0 "$dockerd" 2>/dev/null || { wait "$dockerd" || exit $?; exit 1; }
  sleep 1
done

# GKE's gVisor takes SNAT only with a protocol (no bare rule, no MASQUERADE), so a container's ICMP stays
# unrewritten. Only forwarded container traffic matches; a dockerd without egress still beats a dead one.
for proto in tcp udp; do
  iptables-legacy -t nat -A POSTROUTING -o eth0 ! -s "$POD_IP" -p "$proto" -j SNAT --to-source "$POD_IP" ||
    echo "poseidon-dind-gvisor: $proto SNAT rejected, containers cannot reach the network over $proto" >&2
done

# Forwarded TCP stalls seconds per new connection and forwarded DNS loses replies under gVisor; the relay
# speaks both from the pod's own stack. The sources are docker's default address pools.
while kill -0 "$dockerd" 2>/dev/null; do
  "$bin/poseidon-dind-net" || sleep 1
done &
for pool in 172.16.0.0/12 192.168.0.0/16; do
  iptables-legacy -t nat -A PREROUTING -s "$pool" ! -d "$pool" -p tcp -j REDIRECT --to-ports 15001 &&
    iptables-legacy -t nat -A PREROUTING -s "$pool" -p udp --dport 53 -j REDIRECT --to-ports 15053 ||
    echo "poseidon-dind-gvisor: redirect for $pool rejected, its containers use the slow forwarded path" >&2
done

status=0
wait "$dockerd" || status=$?
# A trapped signal returns wait early; dockerd is still shutting down.
if kill -0 "$dockerd" 2>/dev/null; then
  status=0
  wait "$dockerd" || status=$?
fi
exit "$status"

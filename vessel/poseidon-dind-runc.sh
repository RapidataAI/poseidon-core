#!/bin/sh
# runc for a gvisor dind sidecar, found first on dockerd's PATH: adds --no-new-keyring to create and run.
# GKE's gVisor never frees a container's session keyring, so around the 200th start every start fails.
sub=
skip=
for a; do
  shift
  set -- "$@" "$a"
  [ -z "$sub" ] || continue
  if [ -n "$skip" ]; then
    skip=
    continue
  fi
  case $a in
  --root | --log | --log-format | --criu | --rootless) skip=1 ;;
  -*) ;;
  *)
    sub=$a
    case $a in create | run) set -- "$@" --no-new-keyring ;; esac
    ;;
  esac
done
exec "${POSEIDON_DIND_RUNC:-/usr/local/bin/runc}" "$@"

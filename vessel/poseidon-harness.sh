#!/usr/bin/env bash
# Sourced by core scripts: the harness directories ($P/harnesses/<id>/ and each module's, docs/design/harness-contract.md).
# Core calls a harness only through these functions, by path, never by its name.

poseidon_harnesses_root() {
    printf '%s' "${POSEIDON_HARNESSES_DIR:-$(cd "$(dirname "${BASH_SOURCE[0]}")/../harnesses" 2>/dev/null && pwd)}"
}

# poseidon_harness_roots prints where harnesses are looked up, one per line: core's always first, then the
# modules' from POSEIDON_HARNESS_ROOTS, else from modules.env (a pod exec has neither BASH_ENV nor the entrypoint's env).
poseidon_harness_roots() {
    local core roots
    core="$(poseidon_harnesses_root)"
    roots="${POSEIDON_HARNESS_ROOTS:-}"
    [[ -n "$roots" ]] || roots="$(sed -n "/^export POSEIDON_HARNESS_ROOTS='/{s/^export POSEIDON_HARNESS_ROOTS='\(.*\)'\$/\1/p;q;}" \
        "${POSEIDON_MODULES_ENV:-/run/poseidon/modules.env}" 2>/dev/null || true)"
    printf '%s\n' "$core"
    tr ':' '\n' <<<"$roots" | grep -vxF -e "$core" -e '' || true
}

# poseidon_harness_dir <id> prints the id's directory; fails on a malformed id or a missing root or directory.
poseidon_harness_dir() {
    local id="$1" root
    [[ "$id" =~ ^[a-z][a-z0-9]*(-[a-z0-9]+)*$ ]] || return 1
    while IFS= read -r root; do
        [[ -n "$root" && -f "$root/$id/harness.json" ]] || continue
        printf '%s' "$root/$id"
        return 0
    done < <(poseidon_harness_roots)
    return 1
}

# poseidon_harness_field <id> <key> prints harness id's harness.json <key>, a list one entry per line; the keys
# are pkg/harness.Manifest's (`poseidon-init harness-field`). Fails on an unknown key or an unreadable file.
poseidon_harness_field() {
    "${POSEIDON_BIN:-$(dirname "${BASH_SOURCE[0]}")}/poseidon-init" harness-field "$1" "$2"
}

# poseidon_harness_paths <field> prints the union of every installed harness.json's <field> list, one
# relative path or glob per line; an entry that is absolute or climbs out with .. is dropped.
poseidon_harness_paths() {
    "${POSEIDON_BIN:-$(dirname "${BASH_SOURCE[0]}")}/poseidon-init" harness-field --all "$1" 2>/dev/null || true
}

# POSEIDON_HARNESS_UNSUPPORTED is the exit code a harness executable answers a stage it does not implement with.
POSEIDON_HARNESS_UNSUPPORTED=64

# poseidon_harness_step <dir> <executable> [args...] runs a harness executable if it ships one and exports
# what it wrote to $POSEIDON_HARNESS_ENV (NAME=value or unset NAME lines); returns its exit code, 0 for a
# stage it answers as unsupported (64).
poseidon_harness_step() {
    local dir="$1" exe="$2" rc=0
    shift 2
    [[ -x "$dir/$exe" ]] || return 0
    POSEIDON_HARNESS_ENV="$(mktemp /tmp/.poseidon-harness-env.XXXXXX)" || return 1
    export POSEIDON_HARNESS_ENV
    "$dir/$exe" "$@" || rc=$?
    if ((rc == 0)); then
        set -a
        # shellcheck source=/dev/null
        . "$POSEIDON_HARNESS_ENV" || rc=$?
        set +a
    elif ((rc == POSEIDON_HARNESS_UNSUPPORTED)); then
        echo "INFO: $dir/$exe $* is unsupported by this harness; skipped" >&2
        rc=0
    fi
    rm -f "$POSEIDON_HARNESS_ENV"
    unset POSEIDON_HARNESS_ENV
    return "$rc"
}

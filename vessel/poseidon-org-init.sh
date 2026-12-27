#!/usr/bin/env bash
# Sourced by the entrypoint. run_org_init [dir] runs each executable *.sh in dir (/opt/org/init.d) in lexical order;
# a script exports by appending export/unset lines to $POSEIDON_ORG_ENV; it backgrounds daemons, and a failure only warns.
run_org_init() {
    local dir="${1:-/opt/org/init.d}" script rc
    local -
    set +u
    [[ -d "$dir" ]] || return 0
    POSEIDON_ORG_ENV="$(mktemp /tmp/.poseidon-org-env.XXXXXX)" || return 0
    export POSEIDON_ORG_ENV
    for script in "$dir"/*.sh; do
        [[ -f "$script" && -x "$script" ]] || continue
        : >"$POSEIDON_ORG_ENV"
        rc=0
        "$script" || rc=$?
        (( rc == 0 )) || echo "WARN: org init $(basename "$script") exited $rc" >&2
        # shellcheck source=/dev/null
        . "$POSEIDON_ORG_ENV" || echo "WARN: org init $(basename "$script") wrote env lines bash cannot source" >&2
    done
    rm -f "$POSEIDON_ORG_ENV"
    unset POSEIDON_ORG_ENV
}

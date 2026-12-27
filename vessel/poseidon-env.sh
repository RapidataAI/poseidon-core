# shellcheck shell=sh
# Sourced, never run: BASH_ENV for every non-interactive bash in the pod and the pane wrappers at
# launch. Loads the secrets poseidon-init writes, so a value set mid-session reaches the next command.
__pe_env="${POSEIDON_ENV_FILE:-/run/poseidon/env}"
# Kept apart so poseidon-launch-mark does not hash it: a renewed token must not respawn the agent.
__pe_vcs="${POSEIDON_VCS_ENV_FILE:-/run/poseidon/vcs.env}"

# A value other than the one last loaded was set by the caller (`VAR=x bash script.sh`): it wins.
__pe_kept='' __pe_set='' __pe_v='' __pe_was=''
for __pe_n in ${POSEIDON_ENV_LOADED-}; do
    case $__pe_n in '' | [0-9]* | *[!A-Za-z0-9_]*) continue ;; esac
    eval "__pe_set=\${$__pe_n+x} __pe_v=\${$__pe_n-} __pe_was=\${POSEIDON_ENV_WAS_$__pe_n-}"
    if [ -n "$__pe_set" ] && [ "$__pe_v" != "$__pe_was" ]; then
        __pe_kept="$__pe_kept $__pe_n"
        eval "__pe_keep_$__pe_n=\$__pe_v"
    fi
done

# The image layers once per process tree, later wins: the platform's platform.env, the mounted modules'
# modules.env (PATH included), then the org image's org.env, which may override either.
if [ "${POSEIDON_ENV_LAYERS-}" != 1 ]; then
    case $- in *a*) __pe_a=1 ;; *) __pe_a= ;; esac
    set -a
    for __pe_f in "${POSEIDON_BIN:-/opt/poseidon/bin}/../share/platform.env" \
        "${POSEIDON_MODULES_ENV:-/run/poseidon/modules.env}" "${POSEIDON_ORG_ENV_FILE:-/etc/poseidon/org.env}"; do
        # shellcheck source=/dev/null
        if [ -r "$__pe_f" ]; then . "$__pe_f" || echo "poseidon-env: $__pe_f did not load cleanly" >&2; fi
    done
    [ -n "$__pe_a" ] || set +a
    export POSEIDON_ENV_LAYERS=1
    unset __pe_a
fi

__pe_names=
for __pe_f in "$__pe_env" "$__pe_vcs"; do
    [ -r "$__pe_f" ] || continue
    # shellcheck source=/dev/null
    . "$__pe_f"
    while IFS= read -r __pe_l; do
        case $__pe_l in export\ ?*=*) ;; *) continue ;; esac
        __pe_n=${__pe_l#export }
        __pe_n=${__pe_n%%=*}
        case $__pe_n in [0-9]* | *[!A-Za-z0-9_]*) continue ;; esac
        __pe_names="$__pe_names $__pe_n"
        eval "export POSEIDON_ENV_WAS_$__pe_n=\"\${$__pe_n-}\""
    done <"$__pe_f"
done
export POSEIDON_ENV_LOADED="$__pe_names"

for __pe_n in $__pe_kept; do
    eval "export $__pe_n=\"\$__pe_keep_$__pe_n\"; unset __pe_keep_$__pe_n"
done
unset __pe_env __pe_vcs __pe_kept __pe_names __pe_n __pe_f __pe_l __pe_set __pe_v __pe_was
export GIT_TERMINAL_PROMPT=0

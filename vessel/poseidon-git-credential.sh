#!/usr/bin/env bash
# git credential helper for configured VCS hosts (credential.useHttpPath): picks the longest
# matching namespace token from vcs.env, renewing near expiry.
set -uo pipefail

resolve_env_file() {
    printf '%s' "${POSEIDON_VCS_ENV_FILE:-/run/poseidon/vcs.env}"
}

file="$(resolve_env_file)"
run_dir="$(dirname "$file")"

load() {
    file="$(resolve_env_file)"
    run_dir="$(dirname "$file")"
    # shellcheck source=/dev/null
    [[ -r "$file" ]] && . "$file"
}

# One renewal at a time; a second caller waits for it rather than asking the gateway again.
refresh() {
    local init="${POSEIDON_INIT:-${POSEIDON_BIN:-/opt/poseidon/bin}/poseidon-init}"
    [[ -x "$init" ]] || command -v "$init" >/dev/null 2>&1 || return 0
    if command -v flock >/dev/null 2>&1; then
        (flock -w 30 9 && timeout 30 "$init" env >/dev/null 2>&1) 9>"$run_dir/.vcs.lock"
    else
        timeout 30 "$init" env >/dev/null 2>&1
    fi
    load
}

# One renewal round a minute per stamp: erased (a refused or missing token), widened (a new repo).
claim_round() {
    local stamp="$run_dir/.vcs.$1" now last
    now="$(date +%s)"
    last="$(cat "$stamp" 2>/dev/null || echo 0)"
    ((now - last >= 60)) || return 1
    printf '%s' "$now" >"$stamp" 2>/dev/null
}

host_slug() {
    local s="${1,,}"
    s="${s//[^a-z0-9]/_}"
    printf '%s' "${s^^}"
}

host_known() {
    local target="$1" known="${POSEIDON_VCS_HOSTS:-}" h
    if [[ -z "$known" ]]; then
        known="${POSEIDON_VCS_HOST:-github.com}"
    elif [[ -n "${POSEIDON_VCS_HOST:-}" ]]; then
        known="${known} ${POSEIDON_VCS_HOST}"
    fi
    while IFS= read -r h; do
        [[ -n "$h" ]] || continue
        [[ "${h,,}" == "$target" ]] && return 0
    done <<< "${known// /$'\n'}"
    return 1
}

read_host_vars() {
    local u_var="POSEIDON_VCS_HOST_${slug}_USERNAME"
    local p_var="POSEIDON_VCS_HOST_${slug}_PRIMARY"
    local t_var="POSEIDON_VCS_HOST_${slug}_TOKENS"
    local e_var="POSEIDON_VCS_HOST_${slug}_EXPIRES"
    local err_var="POSEIDON_VCS_HOST_${slug}_ERROR"
    vcs_user="${!u_var:-}"
    vcs_primary="${!p_var:-}"
    vcs_tokens="${!t_var:-}"
    vcs_expires="${!e_var:-}"
    vcs_error="${!err_var:-}"
    vcs_user="${vcs_user:-x-access-token}"
}

# The longest namespace token matching $req_path into token/best_len.
pick_token() {
    token=""
    best_len=0
    [[ -n "$req_path" && -n "$vcs_tokens" ]] || return 0
    local req_lc="${req_path,,}" pair ns_lc
    while IFS= read -r pair; do
        [[ -n "$pair" && "$pair" == *=* ]] || continue
        ns_lc="${pair%%=*}"
        ns_lc="${ns_lc,,}"
        if [[ "$req_lc" == "$ns_lc" || "$req_lc" == "$ns_lc"/* ]] && ((${#ns_lc} > best_len)); then
            best_len=${#ns_lc}
            token="${pair#*=}"
        fi
    done <<< "${vcs_tokens// /$'\n'}"
}

# Whether vcs.repos lists repos for host and leaves out $req_path (a repo made after the mint).
lacks_repo() {
    local list="$run_dir/vcs.repos" want="$host/${req_path,,}" line listed=1
    [[ -r "$list" && "$req_path" == */* ]] || return 1
    while IFS= read -r line; do
        line="${line,,}"
        [[ "$line" == "$host"/* ]] && listed=0
        [[ "$line" == "$want" ]] && return 1
        [[ "$line" == */\* && "$want" == "${line%\*}"* ]] && return 1
    done <"$list"
    return "$listed"
}

op="${1:-}"
declare -A in=()
while IFS='=' read -r k v; do
    [[ -z "$k" ]] && break
    in[$k]="$v"
done

[[ "${in[protocol]:-}" == "https" ]] || exit 0
load
host="${in[host]:-}"
host="${host,,}"
[[ -n "$host" ]] && host_known "$host" || exit 0
slug="$(host_slug "$host")"

case "$op" in
get)
    read_host_vars
    now="$(date +%s)"
    if [[ "$vcs_expires" =~ ^[0-9]+$ ]] && ((vcs_expires - now < 300)); then
        refresh
        read_host_vars
    fi
    # A mint that timed out (at boot, or this renewal) is cached by the gateway moments later: back off and retry.
    if [[ -z "${vcs_primary}${vcs_tokens}" ]] && claim_round erased; then
        for delay in 0 ${POSEIDON_VCS_RETRY_DELAYS:-2 5}; do
            sleep "$delay"
            refresh
            read_host_vars
            [[ -n "${vcs_primary}${vcs_tokens}" ]] && break
        done
    fi
    req_path="${in[path]:-}"
    req_path="${req_path#/}"
    req_path="${req_path%.git}"
    pick_token
    # A namespace we hold a token for, but a repo outside its list: re-mint so the new repo is in it.
    if ((best_len > 0)) && lacks_repo; then
        claim_round widened && POSEIDON_VCS_FRESH=1 refresh
        read_host_vars
        pick_token
    fi
    token="${token:-$vcs_primary}"
    if [[ -z "$token" ]]; then
        echo "poseidon: ${vcs_error:-no VCS credential reached this session for $host}" >&2
        exit 0
    fi
    printf 'username=%s\npassword=%s\n' "$vcs_user" "$token"
    ;;
erase)
    # Host refused the token (401: revoked or expired early): re-mint past the gateway's cache.
    claim_round erased && POSEIDON_VCS_FRESH=1 refresh
    ;;
esac
exit 0

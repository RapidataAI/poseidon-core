#!/usr/bin/env bash
# Installed as gh ahead of the real one: loads the token from vcs.env, renews near expiry,
# picks the token of the repo's owner, and retries once after a refusal or a 404 on a repo made after the mint.
set -uo pipefail

bin="${POSEIDON_BIN:-/opt/poseidon/bin}"
real="${POSEIDON_GH:-/usr/local/bin/gh}"
helper="${POSEIDON_GIT_CREDENTIAL:-$bin/poseidon-git-credential}"

resolve_env_file() {
    printf '%s' "${POSEIDON_VCS_ENV_FILE:-/run/poseidon/vcs.env}"
}

# A GH_TOKEN other than the one poseidon-env.sh last loaded was set by the caller (`GH_TOKEN=x gh …`): gh gets it.
caller_token=""
if [[ -n "${POSEIDON_ENV_WAS_GH_TOKEN+x}" && -n "${GH_TOKEN:-}" && "$GH_TOKEN" != "$POSEIDON_ENV_WAS_GH_TOKEN" ]]; then
    caller_token="$GH_TOKEN"
fi

load() {
    local file
    file="$(resolve_env_file)"
    # shellcheck source=/dev/null
    [[ -r "$file" ]] && . "$file"
    [[ -z "$caller_token" ]] || export GH_TOKEN="$caller_token" GITHUB_TOKEN="$caller_token"
}

load
gh_host="${GH_HOST:-${POSEIDON_VCS_HOST:-github.com}}"
# The credential helper owns renewal (lock, throttle): get renews near expiry, erase on refusal.
printf 'protocol=https\nhost=%s\n\n' "$gh_host" | "$helper" get >/dev/null 2>&1 && load

# The repo the call names (-R o/r, --repo=o/r, repos/o/r), or empty.
find_repo_in_args() {
    local prev="" arg
    for arg in "$@"; do
        if [[ "$prev" == "-R" || "$prev" == "--repo" ]]; then
            printf '%s' "$arg"
            return
        elif [[ "$arg" =~ ^/?repos/([A-Za-z0-9-]+/[A-Za-z0-9._-]+) || "$arg" =~ ^--repo=(.+)$ ]]; then
            printf '%s' "${BASH_REMATCH[1]}"
            return
        fi
        prev="$arg"
    done
}

# vcs.env's GH_TOKEN is the primary installation's; another owner's repo needs that owner's token.
use_token_for_repo() {
    [[ -z "$caller_token" && "$1" =~ ^[A-Za-z0-9-]+/[A-Za-z0-9._-]+$ ]] || return 0
    local token
    token="$(printf 'protocol=https\nhost=%s\npath=%s.git\n\n' "$gh_host" "$1" | "$helper" get 2>/dev/null |
        sed -n 's/^password=//p')"
    [[ -n "$token" ]] && export GH_TOKEN="$token" GITHUB_TOKEN="$token"
}

arg_repo="$(find_repo_in_args "$@")"
use_token_for_repo "$arg_repo"

# An agent opens pull requests through the gateway and merges only its own scratch repos; a person at the
# terminal is not stopped. POSEIDON_AGENT_REPO_PREFIX names those repos.
refuse() {
    printf 'poseidon: %s\n' "$1" >&2
    exit 1
}
# The repo a `gh pr` call acts on: -R, a pull request URL, else the current repo's origin.
policy_repo() {
    local a
    [[ -n "$arg_repo" ]] && { printf '%s' "$arg_repo"; return; }
    for a in "$@"; do
        [[ "$a" =~ ^https?://[^/]+/([^/]+/[^/]+)/pull/[0-9]+ ]] && { printf '%s' "${BASH_REMATCH[1]}"; return; }
    done
    git remote get-url origin 2>/dev/null | sed -E 's#\.git$##; s#^.*[:/]([^/]+/[^/]+)$#\1#'
}
if [[ ! -t 2 && "${1:-}" == pr ]]; then
    case "${2:-}" in
    create | new)
        refuse "gh pr create is refused in a vessel: open the pull request with POST /agent/pr/open (poseidon-api), which authors it as the session's owner."
        ;;
    merge)
        if [[ " $* " != *" --disable-auto "* ]]; then
            repo="$(policy_repo "$@")"
            prefix="${POSEIDON_AGENT_REPO_PREFIX-agent-}"
            [[ -n "$prefix" && "${repo#*/}" == "$prefix"* ]] ||
                refuse "a person merges pull requests on ${repo:-this repo}, so leave it to them. Here only --disable-auto runs, or a merge in a repo named ${prefix:-<none>}*."
        fi
        ;;
    esac
fi

# A terminal keeps gh's own stderr; a refused token there is for the person to see.
[[ -t 2 ]] && exec "$real" "$@"

# gh tells agents to wait with `gh event listen`, which 403s while the App has no event subscriptions.
drop_listen_hint() {
    awk '/^hint: .*use this instead of polling:$/ { skip = 1; next }
         skip && /^(    gh event listen |  - )/ { next }
         { skip = 0; print; fflush() }'
}

err="$(mktemp)"
out="$(mktemp)"
trap 'rm -f "$err" "$out"' EXIT
# The first attempt's stdout waits in $out, so a retry never prints the failed answer before the good one.
{ "$real" "$@" 2>&1 >"$out" | tee "$err" | drop_listen_hint >&2; }
rc=${PIPESTATUS[0]}
retry=0
if ((rc == 0)) || [[ -n "$caller_token" ]]; then
    :
elif grep -qE 'HTTP 401|Bad credentials|token in GH_TOKEN is invalid' "$err"; then
    printf 'protocol=https\nhost=%s\n\n' "$gh_host" | "$helper" erase >/dev/null 2>&1
    load
    use_token_for_repo "$arg_repo"
    retry=1
elif grep -qE 'HTTP 404|Could not resolve to a Repository' "$err"; then
    # A repo made after the mint: the helper re-mints for it, then gh runs once more.
    repo="$(grep -oE "Repository with the name '[A-Za-z0-9-]+/[A-Za-z0-9._-]+'" "$err" | head -n1 |
        sed -E "s#^Repository with the name '##; s#'\$##")"
    # `gh api repos/o/r` prints only "Not Found (HTTP 404)": take the repo from the call.
    repo="${repo:-$arg_repo}"
    before="${GH_TOKEN:-}"
    use_token_for_repo "$repo"
    [[ "${GH_TOKEN:-}" != "$before" ]] && retry=1
fi
if ((retry)); then
    { "$real" "$@" 2>&1 1>&3 3>&- | drop_listen_hint >&2; } 3>&1
    rc=${PIPESTATUS[0]}
else
    cat "$out"
fi
exit "$rc"

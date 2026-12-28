#!/usr/bin/env bash
# Git-identity + Co-Authored-By setup, sourced by entrypoint.sh. Commits go out as the GitHub App's
# bot, which poseidon-init sets from the gateway; the prepare-commit-msg hook reads the co-author from a FILE.

# poseidon_setup_git_identity resolves the co-author from POSEIDON_USER_* and
# writes (or clears) the co-author file the hook consumes. Idempotent.
poseidon_setup_git_identity() {
    local user_name user_email bot_name bot_email
    local coauthor_name coauthor_email

    user_name="${POSEIDON_USER_NAME:-}"
    user_email="${POSEIDON_USER_EMAIL:-}"
    # The OIDC `name` claim is sometimes blank or the email itself, which a commit trailer would publish.
    if [[ -z "$user_name" || "$user_name" =~ [^[:space:]]@[^[:space:]] ]]; then
        user_name="${user_email%@*}"
    fi

    bot_name="${POSEIDON_GIT_AUTHOR_NAME:-Poseidon}"
    bot_email="${POSEIDON_GIT_AUTHOR_EMAIL:-noreply@poseidon.invalid}"
    git config --global user.name "$bot_name"
    git config --global user.email "$bot_email"

    coauthor_name="$user_name"
    coauthor_email="$user_email"

    # The VCS provider names the owner's linked account (a noreply address) so commits link to it.
    local vcs_file="${POSEIDON_VCS_ENV_FILE:-/run/poseidon/vcs.env}" linked="" login=""
    # shellcheck source=/dev/null
    if [[ -r "$vcs_file" ]]; then
        linked="$(. "$vcs_file" 2>/dev/null; printf '%s' "${POSEIDON_VCS_COAUTHOR_EMAIL:-}")"
        login="$(. "$vcs_file" 2>/dev/null; printf '%s' "${POSEIDON_VCS_LOGIN:-}")"
    fi
    [[ -n "$linked" ]] && coauthor_email="$linked"
    [[ -n "$login" ]] && coauthor_name="$login"

    # The hook defaults to this path when the env var is unset; resolve to the same.
    export POSEIDON_COAUTHOR_FILE="${POSEIDON_COAUTHOR_FILE:-${DATA_DIR:-/data}/workspace/.poseidon-coauthor}"
    if [[ -n "$coauthor_name" && -n "$coauthor_email" ]]; then
        mkdir -p "$(dirname "$POSEIDON_COAUTHOR_FILE")" 2>/dev/null || true
        cat > "${POSEIDON_COAUTHOR_FILE}" <<USEREOF
name=${coauthor_name}
email=${coauthor_email}
USEREOF
        echo "INFO: Git author set to bot: ${bot_name}; Co-Authored-By: ${coauthor_name} <${coauthor_email}>"
    else
        rm -f "${POSEIDON_COAUTHOR_FILE}"
        echo "INFO: Git author set to bot: ${bot_name}; no OIDC user — Co-Authored-By trailer disabled"
    fi
}

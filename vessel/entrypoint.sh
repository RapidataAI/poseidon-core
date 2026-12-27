#!/usr/bin/env bash
set -euo pipefail

# K8s ignores Dockerfile USER under RunAsUser, so HOME may be unset.
export HOME="${HOME:-/home/agent}"

export POSEIDON_BIN="${POSEIDON_BIN:-/opt/poseidon/bin}"
set -a
# shellcheck source=/dev/null
. "$POSEIDON_BIN/../share/platform.env"
set +a
if ! "$POSEIDON_BIN/poseidon-init" doctor; then
    echo "FATAL: the pod image does not meet the poseidon-platform contract; the agent will not start" >&2
    exec sleep infinity
fi
# Doctor wrote modules.env; take the image layers (platform, modules, the org image's org.env) as every shell will.
unset POSEIDON_ENV_LAYERS
# shellcheck source=/dev/null
. "$POSEIDON_BIN/poseidon-env.sh"

# Pin C.UTF-8 so TUI renderers emit Unicode box-drawing/arrows instead of underscores.
export LANG="${LANG:-C.UTF-8}"
export LC_ALL="${LC_ALL:-C.UTF-8}"

# Every non-interactive bash sources poseidon-env.sh so updated secrets reach the next command.
export BASH_ENV=${POSEIDON_BIN:-/opt/poseidon/bin}/poseidon-env.sh

# Container-local (/tmp, never PVC) so elapsed [boot +N.NNNs] marks measure this pod start.
BOOT_T0_MS="$(date +%s%3N)"
export POSEIDON_BOOT_T0_FILE="${POSEIDON_BOOT_T0_FILE:-/tmp/.poseidon-boot-t0-ms}"
printf '%s' "$BOOT_T0_MS" > "$POSEIDON_BOOT_T0_FILE" 2>/dev/null || true
boot_phase() {
    local t0 now_ms elapsed
    t0="$BOOT_T0_MS"
    [[ -r "$POSEIDON_BOOT_T0_FILE" ]] && t0="$(<"$POSEIDON_BOOT_T0_FILE")"
    [[ "$t0" =~ ^[0-9]+$ ]] || t0="$BOOT_T0_MS"
    now_ms="$(date +%s%3N)"
    elapsed=$(( now_ms - t0 ))
    (( elapsed < 0 )) && elapsed=0
    printf 'INFO: [boot +%d.%03ds] %s\n' "$(( elapsed / 1000 ))" "$(( elapsed % 1000 ))" "$*" >&2
}
boot_phase "entrypoint start (harness=${POSEIDON_HARNESS:-default} provider=${POSEIDON_PROVIDER:-default})"

DATA_DIR="${DATA_DIR:-/data}"

# shellcheck source=/dev/null
. "${POSEIDON_BIN}"/poseidon-harness.sh

# Vendor notices (each harness.json's noticeFiles) count as accepted only when a person accepted them
# in a pane, or while the deployer pre-accepts; the marker says which wrote the cache.
consent_marker="${DATA_DIR}/.poseidon/cli-consent"
consent_by="$(cat "$consent_marker" 2>/dev/null || true)"
# A new owner never inherits the previous one's acceptance.
[[ "$(tr -d '[:space:]' 2>/dev/null < "${DATA_DIR}/.poseidon-owner-id")" \
    == "$(printf '%s' "${POSEIDON_OWNER_ID:-}" | tr -d '[:space:]')" ]] || consent_by=""
if [[ "${POSEIDON_PREACCEPT_CLI_NOTICES:-}" != 1 && "$consent_by" != person ]]; then
    while IFS= read -r notice; do
        # Unquoted on purpose: a notice file may be a glob.
        # shellcheck disable=SC2086
        rm -f "${DATA_DIR}"/$notice
    done < <(poseidon_harness_paths noticeFiles)
fi
# Ephemeral boot/runtime files live off the PVC so a full /data never bricks pod boot or ttyd.
POSEIDON_RUNTIME_DIR="${POSEIDON_RUNTIME_DIR:-/run/poseidon/runtime}"
if ! mkdir -p "$POSEIDON_RUNTIME_DIR" 2>/dev/null; then
    POSEIDON_RUNTIME_DIR="/tmp/poseidon-runtime"
    mkdir -p "$POSEIDON_RUNTIME_DIR"
fi
export POSEIDON_RUNTIME_DIR

mkdir -p "${DATA_DIR}/.poseidon" 2>/dev/null || true
if [[ "${POSEIDON_PREACCEPT_CLI_NOTICES:-}" == 1 ]]; then
    printf 'deployer\n' > "$consent_marker" 2>/dev/null || echo "WARN: could not write cli-consent (disk full?)" >&2
else
    printf 'person\n' > "$consent_marker" 2>/dev/null || echo "WARN: could not write cli-consent (disk full?)" >&2
fi

# The harness directory sets up its agent CLI (docs/design/harness-contract.md): `boot pre` runs before
# poseidon-init boot, `boot post` after it; either names the pane's wrapper.
harness_id="${POSEIDON_HARNESS:-}"
if [[ -z "$harness_id" ]]; then
    echo "FATAL: POSEIDON_HARNESS is empty; every vessel names its harness (spec.harness)" >&2
    exit 1
fi
export POSEIDON_HARNESS="$harness_id"
if ! harness_dir="$(poseidon_harness_dir "$harness_id")"; then
    echo "FATAL: harness ${harness_id} has no directory under $(poseidon_harness_roots | paste -sd" ")" >&2
    exit 1
fi
export DATA_DIR
unset POSEIDON_WRAPPER POSEIDON_CLI_PRESEED_FAILED
if ! poseidon_harness_step "$harness_dir" boot pre; then
    echo "FATAL: $harness_dir/boot pre failed; the agent will not start" >&2
    exit 1
fi
boot_phase "harness ${harness_id} boot pre done"

# ttyd's titleFixed: the vessel's summary when the gateway already holds one (a woken vessel), else its name.
# One lookup in the background beside the boot, so ttyd never waits on it.
session_tab_title_file="${POSEIDON_RUNTIME_DIR}/session-tab-title"
fetch_session_tab_title() {
    if [[ -z "${HOSTNAME:-}" || -z "${POSEIDON_GATEWAY_URL:-}" || -z "${POSEIDON_AUTH_TOKEN:-}" ]] \
        || ! command -v poseidon-api >/dev/null 2>&1; then
        return 0
    fi
    local body summary
    body="$(POSEIDON_VESSEL_NAME="${POSEIDON_VESSEL_NAME:-$HOSTNAME}" poseidon-api '/agent/vessels?self=1' \
        --max-time 5 2>/dev/null)" || return 0
    summary="$(jq -r '.[0].summary // empty' <<<"$body" 2>/dev/null)" || return 0
    [[ -n "$summary" ]] || return 0
    # Collapse any newlines/tabs — the value is a single ttyd client option.
    printf '⚓ %s' "$(printf '%s' "$summary" | tr '\n\t' '  ')" > "${session_tab_title_file}.tmp" \
        && mv -f "${session_tab_title_file}.tmp" "$session_tab_title_file"
}
session_tab_title() {
    local title=""
    [[ -r "$session_tab_title_file" ]] && title="$(<"$session_tab_title_file")"
    printf '%s' "${title:-⚓ ${HOSTNAME:-poseidon}}"
}

# --- Set up git credentials ---
setup_git_ssh() {
    echo "$GIT_SSH_KEY" | base64 -d > "$HOME/.ssh/id_ed25519"
    chmod 600 "$HOME/.ssh/id_ed25519"
    cat > "$HOME/.ssh/config" <<'SSH_CONFIG'
Host *
    StrictHostKeyChecking yes
    LogLevel ERROR
SSH_CONFIG
    chmod 600 "$HOME/.ssh/config"
    export GIT_SSH_COMMAND="ssh -F $HOME/.ssh/config"
}

vcs_env_file() {
    printf '%s' "${POSEIDON_VCS_ENV_FILE:-/run/poseidon/vcs.env}"
}

# Collect configured VCS hosts from vcs.env and POSEIDON_VCS_HOST; empty when VCS is disabled.
vcs_hosts() {
    local raw="${POSEIDON_VCS_HOSTS:-}" vcs_file h seen=" "
    vcs_file="$(vcs_env_file)"
    if [[ -r "$vcs_file" ]]; then
        # shellcheck source=/dev/null
        raw="${raw:+${raw} }$(. "$vcs_file" 2>/dev/null; printf '%s' "${POSEIDON_VCS_HOSTS:-}")"
    fi
    [[ -n "${POSEIDON_VCS_HOST:-}" ]] && raw="${raw:+${raw} }${POSEIDON_VCS_HOST}"
    [[ -n "${raw// /}" ]] || return 0
    while IFS= read -r h; do
        [[ -n "$h" ]] || continue
        h="${h,,}"
        [[ "$seen" == *" $h "* ]] && continue
        seen+="$h "
        printf '%s\n' "$h"
    done <<< "${raw// /$'\n'}"
}

# git asks poseidon-git-credential for every configured VCS host (useHttpPath passes the repo)
# so renewed tokens take effect without embedding tokens in git config.
setup_git_https() {
    local host
    while IFS= read -r host; do
        [[ -n "$host" ]] || continue
        git config --global --replace-all "credential.https://${host}.helper" "!${POSEIDON_BIN}/poseidon-git-credential"
        git config --global "credential.https://${host}.useHttpPath" true
        git config --global --unset-all "url.https://${host}/.insteadOf" 2>/dev/null || true
        git config --global --add "url.https://${host}/.insteadOf" "git@${host}:"
        git config --global --add "url.https://${host}/.insteadOf" "ssh://git@${host}/"
    done < <(vcs_hosts)
}

# Never a prompt: a git or gh call without a credential fails at once with the helper's reason.
export GIT_TERMINAL_PROMPT=0
if [[ -n "${GIT_SSH_KEY:-}" ]]; then
    setup_git_ssh
else
    setup_git_https
fi

# The gateway renews a running vessel's tokens 20 minutes before expiry and re-mints any under 15,
# so wake 10-13 minutes before the earliest expiry (jittered); 5 minutes when there is no token yet.
start_vcs_refresh() {
    ( while :; do
        local wait=300 exp vcs_file
        vcs_file="$(vcs_env_file)"
        # shellcheck source=/dev/null
        exp="$(. "$vcs_file" 2>/dev/null; echo "${POSEIDON_VCS_TOKEN_EXPIRES:-}")"
        [[ "$exp" =~ ^[0-9]+$ ]] && wait=$((exp - $(date +%s) - 600 - RANDOM % 180))
        ((wait < 60)) && wait=60
        sleep "$wait"
        "${POSEIDON_BIN}/poseidon-init" env >/dev/null 2>&1 || echo "WARN: VCS token refresh or MCP re-render failed" >&2
    done & )
}

# --- Ensure data directories exist (PVC may be empty on first run) ---
mkdir -p "${DATA_DIR}/workspace"

# Repos lock their own Playwright, so `npx playwright install` lands that revision on the PVC beside a module's
# (/opt/poseidon-modules/*/ms-playwright); a .links entry names its playwright-core, so Playwright's GC keeps the links.
seed_playwright_browsers() {
    local baked core entry
    mkdir -p "$PLAYWRIGHT_BROWSERS_PATH/.links" || return 0
    find "$PLAYWRIGHT_BROWSERS_PATH" -maxdepth 1 -xtype l -delete 2>/dev/null || true
    for baked in "${POSEIDON_MODULES_ROOT:-/opt/poseidon-modules}"/*/ms-playwright; do
        [[ -d "$baked" ]] || continue
        for entry in "$baked"/*/; do
            [[ -e "$PLAYWRIGHT_BROWSERS_PATH/$(basename "$entry")" ]] || ln -s "${entry%/}" "$PLAYWRIGHT_BROWSERS_PATH/" || true
        done
        for core in "${baked%/ms-playwright}"/playwright/lib/node_modules/{*,@*/*}/node_modules/playwright-core; do
            [[ -d "$core" ]] && printf '%s' "$core" > "$PLAYWRIGHT_BROWSERS_PATH/.links/$(printf '%s' "$core" | sha1sum | cut -d' ' -f1)" || true
        done
    done
    return 0
}
export PLAYWRIGHT_BROWSERS_PATH="${PLAYWRIGHT_BROWSERS_PATH:-${DATA_DIR}/.cache/ms-playwright}"
seed_playwright_browsers
# A venv on the PVC links to the Python uv downloaded for it; off the PVC, a wake leaves it dangling and empty.
export UV_PYTHON_INSTALL_DIR="${UV_PYTHON_INSTALL_DIR:-${DATA_DIR}/.local/share/uv/python}"

# Symlink ~/workspace to the PVC so clones survive sleep/wake without clobbering existing PVC files.
HOME_WORKSPACE="${HOME}/workspace"
if [[ ! -L "$HOME_WORKSPACE" ]]; then
    if [[ -d "$HOME_WORKSPACE" ]]; then
        cp -an "$HOME_WORKSPACE/." "${DATA_DIR}/workspace/" 2>/dev/null || true
        rm -rf "$HOME_WORKSPACE"
    fi
    ln -sfn "${DATA_DIR}/workspace" "$HOME_WORKSPACE"
fi

# Trust session CA + POSEIDON_CA_CERT_* via a PVC bundle (system store is read-only).
# Re-encode with openssl so a malformed PEM never stops openssl loading subsequent certs.
pem_certs() {
    openssl crl2pkcs7 -nocrl -certfile /dev/stdin 2>/dev/null \
        | openssl pkcs7 -print_certs 2>/dev/null \
        | sed -n '/^-----BEGIN CERTIFICATE-----$/,/^-----END CERTIFICATE-----$/p'
}
extra_cas="${POSEIDON_RUNTIME_DIR}/extra-cas.crt"
ca_bundle="${POSEIDON_RUNTIME_DIR}/ca-bundle.crt"
: > "$extra_cas"
trust_ca() {
    local pem
    pem="$(pem_certs <<< "$2" || true)"
    if [[ -z "$pem" ]]; then
        echo "WARN: $1 is empty or not a PEM certificate; not trusting it"
        return 0
    fi
    printf '%s\n' "$pem" >> "$extra_cas"
    echo "INFO: trusting $1"
}
session_ca="/etc/poseidon/session-tls/ca.crt"
if [[ -s "$session_ca" ]]; then
    trust_ca "$session_ca" "$(cat "$session_ca")"
fi
mapfile -t ca_vars < <(compgen -e POSEIDON_CA_CERT_ | sort || true)
for ca_var in "${ca_vars[@]}"; do
    trust_ca "$ca_var" "${!ca_var}"
done
if [[ -s "$extra_cas" ]]; then
    cat /etc/ssl/certs/ca-certificates.crt "$extra_cas" > "$ca_bundle"
    export SSL_CERT_FILE="$ca_bundle"      # openssl-linked tools and rustls-native-certs
    export CURL_CA_BUNDLE="$ca_bundle"
    export REQUESTS_CA_BUNDLE="$ca_bundle" # python requests ships its own certifi bundle
    export NODE_EXTRA_CA_CERTS="$extra_cas"
    echo "INFO: private CAs trusted (bundle at ${ca_bundle})"
else
    rm -f "$extra_cas" "$ca_bundle"
    echo "INFO: no usable session CA or POSEIDON_CA_CERT_*; only the system CAs are trusted"
fi
# After the CA bundle, which the gateway call may need.
fetch_session_tab_title &

# --- Org boot hook: the org image's /opt/org/init.d, after the CA bundle so its clients trust the private CAs ---
# shellcheck source=/dev/null
. "${POSEIDON_BIN:-/opt/poseidon/bin}"/poseidon-org-init.sh
run_org_init
boot_phase "org init done"

# git/gh push with App installation tokens (bot author set by poseidon-init); the OIDC user is Co-Authored-By.
# shellcheck source=/dev/null
. "${POSEIDON_BIN:-/opt/poseidon/bin}"/poseidon-git-identity.sh
poseidon_setup_git_identity
boot_phase "git identity configured"

# --- Global git hooks: the Co-Authored-By trailer, module prepare-commit-msg.d hooks, no push to main ---
mkdir -p "$HOME/.githooks"
cp -a "$POSEIDON_PLATFORM_ROOT/share/githooks/." "$HOME/.githooks/"
# poseidon-os sets HUSKY=0, or npm's `prepare: husky` would repoint core.hooksPath away from this dir.
git config --global core.hooksPath "$HOME/.githooks"

boot_phase "commit hooks installed"

# The operator mounts the ghcr pull secret outside $HOME: a mount under ~/.docker leaves it root-owned,
# so buildx and `docker login` can't write. Keep a copy a restarted container already has.
if [[ -r /etc/poseidon/docker/config.json ]]; then
    install -d -m 0700 "$HOME/.docker"
    [[ -e "$HOME/.docker/config.json" ]] || install -m 0600 /etc/poseidon/docker/config.json "$HOME/.docker/config.json"
fi

# Restore archived conversations on first boot before prompt guard and harness indexing.
if [[ ! -f "${DATA_DIR}/.poseidon-cli-initialized" ]]; then
    "${POSEIDON_BIN:-/opt/poseidon/bin}"/poseidon-transcripts.sh restore || true
fi

# Prevent re-delivering POSEIDON_INITIAL_PROMPT across pod restarts (PVC sentinel touched when staged).
PROMPT_SENTINEL="${DATA_DIR}/.poseidon-prompt-seeded"
if [[ -n "${POSEIDON_INITIAL_PROMPT:-}" ]] && [[ -f "$PROMPT_SENTINEL" ]]; then
    echo "INFO: Initial prompt already seeded on a prior run — skipping"
    unset POSEIDON_INITIAL_PROMPT
fi

echo "INFO: consolidated config via poseidon-init boot"
poseidon-init boot
# shellcheck source=/dev/null  # written by `poseidon-init boot` above
[[ -f "${DATA_DIR}/.poseidon-boot.env" ]] && source "${DATA_DIR}/.poseidon-boot.env"
if [[ -z "${GIT_SSH_KEY:-}" ]]; then
    setup_git_https
    if [[ -n "$(vcs_hosts)" ]]; then
        vcs_file="$(vcs_env_file)"
        # shellcheck source=/dev/null
        vcs_state="$( . "$vcs_file" 2>/dev/null
            if [[ -n "${POSEIDON_VCS_HOSTS:-}" ]]; then
                ok=0
                err=""
                while IFS= read -r h; do
                    [[ -n "$h" ]] || continue
                    s="${h,,}"; s="${s//[^a-z0-9]/_}"; s="${s^^}"
                    p_var="POSEIDON_VCS_HOST_${s}_PRIMARY"
                    e_var="POSEIDON_VCS_HOST_${s}_ERROR"
                    if [[ -n "${!p_var:-}" ]]; then ok=1; elif [[ -z "$err" ]]; then err="${!e_var:-}"; fi
                done <<< "${POSEIDON_VCS_HOSTS// /$'\n'}"
                ((ok == 1)) || echo "${err:-the gateway sent no VCS token}"
            else
                echo "the gateway sent no VCS token"
            fi)"
        [[ -z "$vcs_state" ]] || echo "WARNING: no VCS credential in this vessel: $vcs_state" >&2
    fi
fi
[[ -n "$(vcs_hosts)" ]] && start_vcs_refresh
boot_phase "workspace + MCP + wizard-skip state ready"

# After poseidon-init boot, so the harness's daemons read the final MCP config; they outlive the step.
if ! poseidon_harness_step "$harness_dir" boot post; then
    echo "FATAL: $harness_dir/boot post failed; the agent will not start" >&2
    exit 1
fi
if [[ -z "${POSEIDON_WRAPPER:-}" ]]; then
    echo "FATAL: $harness_dir/boot named no wrapper (POSEIDON_WRAPPER) for the pane" >&2
    exit 1
fi
boot_phase "harness ${harness_id} boot post done"

if [[ -x "${POSEIDON_BIN:-/opt/poseidon/bin}/poseidon-disk-watch.sh" ]]; then
    "${POSEIDON_BIN:-/opt/poseidon/bin}"/poseidon-disk-watch.sh >> "${POSEIDON_RUNTIME_DIR}/disk-watch.log" 2>&1 &
fi

# Foreground cli setup before terminal opens: staged prompt, tmux.conf, and 0600 env snapshot for attach/recreate.
if [[ -n "${POSEIDON_INITIAL_PROMPT:-}" ]]; then
    printf '%s' "$POSEIDON_INITIAL_PROMPT" > "${DATA_DIR}/.poseidon-initial-prompt"
    touch "$PROMPT_SENTINEL"
    echo "INFO: initial prompt staged for cli wrapper"
fi

# Keep a user-edited /data/tmux.conf; otherwise write the managed one off-PVC.
if [[ -f "${DATA_DIR}/tmux.conf" ]] && ! grep -q '^# managed by poseidon' < <(head -n1 "${DATA_DIR}/tmux.conf"); then
    TMUX_CONF="${DATA_DIR}/tmux.conf"
else
    TMUX_CONF="${POSEIDON_RUNTIME_DIR}/tmux.conf"
    cat > "$TMUX_CONF" <<'TMUXCONF'
# managed by poseidon — delete this first line to keep your own edits across pod restarts
set -g mouse on
set -g history-limit 50000
set -s escape-time 10
# Size a session nobody is attached to generously. tmux's 80x24 default is what
# the agent's TUI renders into between attaches — which is most of the time —
# and the operator reads the composer out of that pane to verify a pasted prompt
# landed. At 24 rows an ordinary prompt's input box overflows the pane, the row
# the composer is located by scrolls off, and the verification goes blind. An
# attaching client resizes the window to its own dimensions as usual.
set -g default-size 200x50
set -g focus-events on
set -g default-terminal "tmux-256color"
set -ga terminal-overrides ",*:Tc"
# Let the OSC 777 desktop notifications from poseidon-terminal-notify-hook.sh
# reach the attached terminal — tmux otherwise swallows OSC it doesn't grok.
set -g allow-passthrough on
# Status bar names the vessel (#h). bg=default keeps it see-through over the
# dashboard's translucent terminal; a solid colour paints an opaque band.
set -g status-style "bg=default,fg=colour255"
set -g message-style "bg=default,fg=colour255"
set -g status-left "⚓ #h "
set -g status-left-length 40
set -g status-right "%H:%M "
TMUXCONF
fi
ln -sf "$TMUX_CONF" "$HOME/.tmux.conf"

# 0600 env snapshot (carries secrets) re-sourced by attach/recreate paths; keep client TERM/LANG/LC_*.
# It must forget poseidon-env.sh's load record, or its pod values (a user-only mask is "") outrank the secrets.
( umask 077
  { export -p | grep -vE '^declare -x (TERM|LANG|LC_[A-Z]+|SSH_[A-Z_]+|SHLVL|PWD|OLDPWD|_)='
    echo 'unset POSEIDON_ENV_LOADED'; } > "${POSEIDON_RUNTIME_DIR}/cli-env" )
# The snapshot lives only in memory; drop the PVC copy an older image left behind.
rm -f "${DATA_DIR}/.poseidon-cli-env"

# Background warmup off readiness path. Order is load-bearing: image-fetch -> tmux pre-spawn -> sentinel.
(
    cd "${DATA_DIR}/workspace"
    # Fetch initial prompt images every boot (container fs is ephemeral); best-effort per image.
    if [[ -n "${POSEIDON_INITIAL_IMAGES:-}" && -n "${POSEIDON_GATEWAY_URL:-}" \
          && -n "${POSEIDON_AUTH_TOKEN:-}" && -n "${POSEIDON_VESSEL_NAME:-}" ]]; then
        echo "INFO: fetching initial prompt images"
        while IFS=$'\t' read -r img_id img_path; do
            [[ -z "$img_id" || -z "$img_path" ]] && continue
            mkdir -p "$(dirname "$img_path")"
            if curl -sf --connect-timeout 15 --max-time 600 \
                    -H "Authorization: Bearer ${POSEIDON_AUTH_TOKEN}" \
                    -H "X-Poseidon-Vessel: ${POSEIDON_VESSEL_NAME}" \
                    "${POSEIDON_GATEWAY_URL%/}/agent/image/${img_id}" \
                    -o "$img_path"; then
                echo "INFO: fetched initial image ${img_id}"
            else
                echo "WARN: initial image fetch failed: ${img_id}" >&2
            fi
        done < <(jq -r '.[] | [.id, .path] | @tsv' <<<"$POSEIDON_INITIAL_IMAGES" 2>/dev/null || true)
    fi

    # Base tmux session is always named "agent" (ttyd attach address); the wrapper picks the harness.
    tmux new-session -d -s agent "$POSEIDON_WRAPPER" \
        || echo "WARN: pre-spawn of tmux session failed — the first attach will recreate it" >&2

    [[ -n "${POSEIDON_CLI_PRESEED_FAILED:-}" ]] || touch "${DATA_DIR}/.poseidon-cli-initialized"

    boot_phase "background warmup complete (agent session live)"
) &

# Loopback terminal/editor sit behind audit-proxy, which refuses requests /auth/verify did not sign.
start_audit_proxy() {
    ( while true; do
        "${POSEIDON_BIN:-/opt/poseidon/bin}"/poseidon-init audit-proxy "$@"
        sleep 1
      done ) >> "${POSEIDON_RUNTIME_DIR}/audit-proxy.log" 2>&1 &
}
if command -v ttyd >/dev/null 2>&1; then
    echo "INFO: starting ttyd web terminal on :7681 via the audit proxy (cli mode)"
    start_audit_proxy 0.0.0.0:7681 127.0.0.1:17681 ttyd
    (
        ttyd \
            --interface 127.0.0.1 \
            --port 17681 \
            --writable \
            --url-arg \
            --ping-interval 10 \
            --index "$POSEIDON_PLATFORM_ROOT/share/ttyd/index.html" \
            -t fontSize=14 \
            -t "titleFixed=$(session_tab_title)" \
            -t disableLeaveAlert=true \
            -t macOptionClickForcesSelection=true \
            "${POSEIDON_BIN:-/opt/poseidon/bin}"/poseidon-ttyd-attach.sh \
            >> "${POSEIDON_RUNTIME_DIR}/ttyd.log" 2>&1
    ) &
else
    echo "WARN: ttyd not found in image — browser terminal disabled for this vessel" >&2
fi

boot_phase "cli setup complete (warmup continues in background)"
# PID 1 reaps reparented daemons via wait and handles SIGTERM explicitly.
trap 'exit 0' TERM INT
while :; do
    sleep 3600 &
    wait $! || true
done

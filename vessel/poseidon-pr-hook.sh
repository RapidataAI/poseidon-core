#!/usr/bin/env bash
# Poseidon PostToolUse hook: links opened/pushed PRs & MRs to this vessel via the gateway and appends what
# each mounted module's pr-body.d/* prints to the PR/MR description (docs/adr/0005).
set -uo pipefail

input="$(cat)"

# Normalize harness-specific shell tool payloads (string command or argv array) to the command line.
cmd="$(printf '%s' "$input" | jq -r '
  (.tool_input // {}) | (.command // .cmd // "")
  | if type == "array" then
      (if length >= 3 and (.[-2] | tostring | test("^-[a-z]*c$")) then .[-1] | tostring else map(tostring) | join(" ") end)
    else tostring end
' 2>/dev/null)"

# Match only actual program invocations (after optional env assignments), never grep/cat text.
invokes() {
  grep -Eq "(^|[;&|({]|\\\$\\()[[:space:]]*([A-Za-z_][A-Za-z0-9_]*=[^[:space:]]*[[:space:]]+)*$1" <<<"$cmd"
}

via=""
if invokes 'gh[[:space:]]+pr[[:space:]]+create([[:space:]]|$)'; then via=gh
elif invokes 'glab[[:space:]]+mr[[:space:]]+create([[:space:]]|$)'; then via=glab
elif invokes '(poseidon-api|curl)[[:space:]][^;&|]*/agent/pr/open'; then via=gateway
elif invokes 'git([[:space:]]+-C[[:space:]]+[^[:space:]]+)*[[:space:]]+push([[:space:]]|$)'; then via=push
else exit 0
fi

load_vcs_hosts() {
  local raw="${POSEIDON_VCS_HOSTS:-}" vcs_file="${POSEIDON_VCS_ENV_FILE:-/run/poseidon/vcs.env}" h seen=" "
  if [[ -z "$raw" && -r "$vcs_file" ]]; then
    # shellcheck source=/dev/null
    raw="$(. "$vcs_file" 2>/dev/null; printf '%s' "${POSEIDON_VCS_HOSTS:-}")"
  fi
  [[ -n "${POSEIDON_VCS_HOST:-}" ]] && raw="${raw:+${raw} }${POSEIDON_VCS_HOST}"
  [[ -n "${raw// /}" ]] || raw="github.com"
  while IFS= read -r h; do
    [[ -n "$h" ]] || continue
    h="${h,,}"
    [[ "$seen" == *" $h "* ]] && continue
    seen+="$h "
    printf '%s\n' "$h"
  done <<< "${raw// /$'\n'}"
}

hosts_space=""
hosts_regex=""
while IFS= read -r h; do
  [[ -n "$h" ]] || continue
  hosts_space="${hosts_space:+${hosts_space} }${h}"
  esc="${h//./\\.}"
  hosts_regex="${hosts_regex:+${hosts_regex}|}${esc}"
done < <(load_vcs_hosts)
[[ -n "$hosts_space" ]] || hosts_space="github.com"
[[ -n "$hosts_regex" ]] || hosts_regex='github\.com'

# Parse a GitHub/GHES (/pull/N), GitLab (/-/merge_requests/N), or Forgejo (/pulls/N) URL.
parse_pr_url() {
  local url="$1" rest
  pr_host="" pr_repo="" pr_number="" pr_kind=""
  rest="${url#https://}"
  rest="${rest#http://}"
  pr_host="${rest%%/*}"
  pr_host="${pr_host,,}"
  rest="${rest#*/}"
  case "$rest" in
    */-/merge_requests/*)
      pr_repo="${rest%%/-/merge_requests/*}"
      pr_number="${rest##*/-/merge_requests/}"
      pr_kind="mr"
      ;;
    */pulls/*)
      pr_repo="${rest%%/pulls/*}"
      pr_number="${rest##*/pulls/}"
      pr_kind="pulls"
      ;;
    */pull/*)
      pr_repo="${rest%%/pull/*}"
      pr_number="${rest##*/pull/}"
      pr_kind="pull"
      ;;
    *)
      return 1
      ;;
  esac
  [[ -n "$pr_host" && -n "$pr_repo" && "$pr_number" =~ ^[0-9]+$ ]]
}

# Prints "true"/"false" for an open PR/MR and nothing otherwise, preventing false links.
open_pr_draft() { # host repo number kind
  local host="$1" repo="$2" number="$3" kind="$4"
  case "$kind" in
    pull)
      command -v gh >/dev/null 2>&1 || return 0
      GH_HOST="$host" gh pr view "$number" --repo "$repo" --json state,isDraft \
        --jq 'select(.state == "OPEN") | .isDraft' 2>/dev/null
      ;;
    mr)
      command -v glab >/dev/null 2>&1 || return 0
      GITLAB_HOST="$host" glab mr view "$number" --repo "$repo" -F json 2>/dev/null \
        | jq -r 'select((.state // "") == "opened") | (.draft // .work_in_progress // false)' 2>/dev/null
      ;;
  esac
}

post_pr_link() { # repo number url draft [branch]
  [[ -n "${POSEIDON_GATEWAY_URL:-}" && -n "${POSEIDON_AUTH_TOKEN:-}" && -n "${POSEIDON_VESSEL_NAME:-}" ]] || return 0
  local body
  body="$(jq -nc --arg repo "$1" --argjson number "$2" --arg url "$3" --argjson draft "$4" \
    --arg branch "${5:-}" --arg sessionKey "${POSEIDON_SESSION_KEY:-}" \
    '{repo:$repo, number:$number, url:$url, draft:$draft, branch:$branch, sessionKey:$sessionKey}')" || return 0
  curl -sf -m 5 -X POST "${POSEIDON_GATEWAY_URL%/}/agent/pr" \
    -H "Authorization: Bearer ${POSEIDON_AUTH_TOKEN}" \
    -H "X-Poseidon-Vessel: ${POSEIDON_VESSEL_NAME}" \
    -H "X-Poseidon-Session: ${POSEIDON_SESSION_KEY:-}" \
    -H "Content-Type: application/json" \
    -d "$body" >/dev/null 2>&1
}

link_pr() { post_pr_link "$@" || true; }

watch_pr() { # repo number url
  [[ -n "${POSEIDON_GATEWAY_URL:-}" && -n "${POSEIDON_AUTH_TOKEN:-}" && -n "${POSEIDON_VESSEL_NAME:-}" ]] || return 0
  local body
  body="$(jq -nc --arg repo "$1" --argjson number "$2" --arg url "$3" \
    --arg sessionKey "${POSEIDON_SESSION_KEY:-}" \
    '{repo:$repo, number:$number, url:$url, sessionKey:$sessionKey}')" || return 0
  curl -sf -m 5 -X POST "${POSEIDON_GATEWAY_URL%/}/agent/pr/watch" \
    -H "Authorization: Bearer ${POSEIDON_AUTH_TOKEN}" \
    -H "X-Poseidon-Vessel: ${POSEIDON_VESSEL_NAME}" \
    -H "X-Poseidon-Session: ${POSEIDON_SESSION_KEY:-}" \
    -H "Content-Type: application/json" \
    -d "$body" >/dev/null 2>&1 || true
}

# Extracts "host repo branch" for every branch pushed to a configured VCS host (incl. subgroups).
pushed_branches() {
  awk -v hosts="$1" '
    BEGIN {
      n = split(hosts, arr, /[[:space:]]+/)
      for (i = 1; i <= n; i++) if (arr[i] != "") allowed[tolower(arr[i])] = 1
    }
    /^To / {
      host = ""; repo = ""
      u = $2
      sub(/^[a-zA-Z][a-zA-Z0-9+.-]*:\/\//, "", u)
      sub(/^[^@\/]+@/, "", u)
      if (match(u, /^[^\/:]+[:\/]/)) {
        h = tolower(substr(u, 1, RLENGTH - 1))
        rest = substr(u, RLENGTH + 1)
        if (substr(u, RLENGTH, 1) == ":" && match(rest, /^[0-9]+\//)) {
          rest = substr(rest, RLENGTH + 1)
        }
        sub(/\.git$/, "", rest)
        sub(/\/+$/, "", rest)
        if ((h in allowed) && rest ~ /^[^\/]+(\/[^\/]+)+$/) {
          host = h
          repo = rest
        }
      }
      next
    }
    repo != "" && /^ [ +*=]/ && / -> / && !/\[new tag\]/ {
      for (i = 1; i < NF; i++) if ($i == "->") { b = $(i + 1); sub(/^refs\/heads\//, "", b); print host, repo, b }
    }'
}

if [[ "$via" == "push" ]]; then
  out="$(printf '%s' "$input" | jq -r '
    .tool_response // empty
    | if type == "object" then [.stdout, .stderr, .output, .aggregated_output] | map(select(. != null) | tostring) | join("\n")
      else tostring end' 2>/dev/null)"
  while read -r host repo branch; do
    [[ -n "$host" && -n "$repo" && -n "$branch" ]] || continue
    matches=""
    if [[ "$host" != "gitlab.com" ]] && command -v gh >/dev/null 2>&1; then
      matches="$(GH_HOST="$host" gh pr list --repo "$repo" --head "$branch" --state open --json number,url,isDraft \
        --jq '.[] | "\(.number) \(.url) \(.isDraft)"' 2>/dev/null || true)"
    fi
    if [[ -z "$matches" && "$host" != "github.com" ]] && command -v glab >/dev/null 2>&1; then
      matches="$(GITLAB_HOST="$host" glab mr list --repo "$repo" --source-branch "$branch" --state opened -F json 2>/dev/null \
        | jq -r '.[] | "\(.iid) \(.web_url) \(.draft // .work_in_progress // false)"' 2>/dev/null || true)"
    fi
    while read -r number url draft; do
      [[ "$number" =~ ^[0-9]+$ ]] || continue
      post_pr_link "$repo" "$number" "$url" "${draft:-false}" "$branch" || watch_pr "$repo" "$number" "$url"
    done <<< "$matches"
  done < <(printf '%s\n' "$out" | pushed_branches "$hosts_space" | sort -u)
  exit 0
fi

resp="$(printf '%s' "$input" | jq -r '.tool_response // empty | tostring' 2>/dev/null)"
[[ -n "$resp" ]] || resp="$input"
url_re="https?://(${hosts_regex})/[A-Za-z0-9_.-]+(/[A-Za-z0-9_.-]+)+(/pull/|/-/merge_requests/|/pulls/)[0-9]+"
found="$(printf '%s' "$resp" | grep -oE "$url_re" | sort -u)"
urls=""
drafts=""
while IFS= read -r url; do
  [[ -n "$url" ]] || continue
  parse_pr_url "$url" || continue
  d="$(open_pr_draft "$pr_host" "$pr_repo" "$pr_number" "$pr_kind")"
  [[ "$d" == true || "$d" == false ]] || continue
  urls+="${url}"$'\n'
  drafts+="${d}"$'\n'
done <<< "$found"
[[ -n "$urls" ]] || exit 0

# Only link CLI-created PRs/MRs; /agent/pr/open already links server-side with draft intact.
if [[ "$via" == "gh" || "$via" == "glab" ]]; then
  while IFS= read -r url && IFS= read -r draft <&3; do
    [[ -n "$url" ]] || continue
    parse_pr_url "$url" || continue
    link_pr "$pr_repo" "$pr_number" "$url" "$draft"
  done <<< "$urls" 3<<< "$drafts"
fi

# Each module's pr-body.d executable prints a fragment that opens with its own <!-- marker --> line, or nothing;
# one already in the body is not appended again, and a failing or slow one is logged and skipped.
module_fragments() {
  local f out id log="${POSEIDON_RUNTIME_DIR:-/tmp}/pr-body.log" root="${POSEIDON_MODULES_ROOT:-/opt/poseidon-modules}"
  local -a ids=()
  [[ -n "${POSEIDON_VESSEL_PROFILE:-}" ]] && return 0
  if [[ -n "${POSEIDON_MODULES+x}" ]]; then
    IFS=, read -ra ids <<<"$POSEIDON_MODULES"
  else
    for f in "$root"/*/; do ids+=("$(basename "$f")"); done
  fi
  for id in "${ids[@]}"; do for f in "$root/$id"/pr-body.d/*; do
    [[ -f "$f" && -x "$f" ]] || continue
    if ! out="$(timeout 10 "$f" 2>>"$log")"; then
      echo "pr-body.d: $f failed; skipped" >>"$log"
      continue
    fi
    [[ -n "$out" ]] && printf '%s\0' "$out"
  done; done
}

append_module_fragments() {
  local -a fragments=()
  local frag
  while IFS= read -r -d '' frag; do fragments+=("$frag"); done < <(module_fragments)
  (( ${#fragments[@]} > 0 )) || return 0
  while IFS= read -r url; do
    [[ -n "$url" ]] || continue
    parse_pr_url "$url" || continue
    local cur_body tmp section="" marker
    case "$pr_kind" in
      pull)
        command -v gh >/dev/null 2>&1 || continue
        cur_body="$(GH_HOST="$pr_host" gh pr view "$pr_number" --repo "$pr_repo" --json body -q .body 2>/dev/null)" || continue
        ;;
      mr)
        command -v glab >/dev/null 2>&1 || continue
        cur_body="$(GITLAB_HOST="$pr_host" glab mr view "$pr_number" --repo "$pr_repo" -F json 2>/dev/null | jq -r '.description // ""' 2>/dev/null)" || continue
        ;;
      *) continue ;;
    esac
    for frag in "${fragments[@]}"; do
      marker="${frag%%$'\n'*}"
      grep -qF -- "$marker" <<<"$cur_body" || section+=$'\n\n'"$frag"
    done
    [[ -n "$section" ]] || continue
    tmp="$(mktemp)" || continue
    printf '%s%s\n' "$cur_body" "$section" > "$tmp"
    case "$pr_kind" in
      pull) GH_HOST="$pr_host" gh api -X PATCH "repos/$pr_repo/pulls/$pr_number" -F body=@"$tmp" >/dev/null 2>&1 || true ;;
      mr) GITLAB_HOST="$pr_host" glab mr update "$pr_number" --repo "$pr_repo" --description "$(cat "$tmp")" >/dev/null 2>&1 || true ;;
    esac
    rm -f "$tmp"
  done <<< "$urls"
}
append_module_fragments

exit 0

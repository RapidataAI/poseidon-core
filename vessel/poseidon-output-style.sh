#!/usr/bin/env sh
# The owner's output style (Settings › You): the workspace skill whose frontmatter has
# `output-style: <name>` matching outputStyle in $DATA_DIR/.poseidon/user-settings.
#   (no arg)  SessionStart hook of a harness that has no output-style setting: print the style's body; never fails.
#   --name         print the selected style's name, found or not; exit 1 when none is selected.
#   --body         print the body; exit 1 when no style is selected or found.
#   --description  print the skill's description; exit 1 when no style is selected or found.

mode="${1:-hook}"
style=$(sed -n 's/^outputStyle=//p' "${DATA_DIR:-/data}/.poseidon/user-settings" 2>/dev/null | head -n 1)
case "$style" in *[!a-z0-9-]*) style="" ;; esac

bail() {
    [ "$mode" = hook ] && exit 0
    exit 1
}
[ -n "$style" ] || bail
if [ "$mode" = --name ]; then
    printf '%s\n' "$style"
    exit 0
fi

frontmatter() { "${POSEIDON_BIN:-/opt/poseidon/bin}/poseidon-init" frontmatter "$@" 2>/dev/null; }

# Only skills a pack installed (symlinks into the bundle) count, never a directory the agent wrote.
set --
for f in "${DATA_DIR:-/data}"/workspace/skills/*/SKILL.md; do
    [ -f "$f" ] && [ -L "${f%/SKILL.md}" ] && set -- "$@" "$f"
done
skill_path=""
[ $# -gt 0 ] && skill_path=$(frontmatter output-style "$@" | awk -F '\t' -v want="$style" '$2 == want { print $1; exit }')
[ -n "$skill_path" ] || bail

# The body is the file after its frontmatter; an unterminated fence keeps the whole file.
body=$(awk '
  NR == FNR {
    if (NR == 1 && $0 ~ /^---[[:space:]]*$/) { in_fm = 1; next }
    if (in_fm && $0 ~ /^---[[:space:]]*$/)   { in_fm = 0; closed = 1 }
    next
  }
  FNR == 1 { strip = closed }
  strip && FNR == 1 && $0 ~ /^---[[:space:]]*$/ { skipping = 1; next }
  skipping && $0 ~ /^---[[:space:]]*$/          { skipping = 0; next }
  !skipping { print }
' "$skill_path" "$skill_path") || bail
[ -n "$body" ] || bail
description=$(frontmatter description "$skill_path" | cut -f 2-)

case "$mode" in
    --body)
        printf '%s\n' "$body"
        ;;
    --description)
        printf '%s\n' "${description:-$style}"
        ;;
    *)
        printf '%s output style is active (Settings › You). The ruleset below applies to every response.\n\n%s\n' "$style" "$body"
        ;;
esac

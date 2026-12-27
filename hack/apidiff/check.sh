#!/usr/bin/env bash
# Fails when a package in hack/apidiff/packages.txt lost API against BASE (default: the newest v* tag
# reachable from HEAD). A removed package is a break; a new one is not. Exits 3 on a break, so a caller can
# tell it from the script failing. Usage: hack/apidiff/check.sh [BASE]
set -euo pipefail

core=github.com/RapidataAI/poseidon-core
root="$(cd "$(dirname "$0")/../.." && pwd)"
apidiff="${APIDIFF:-$root/bin/apidiff}"
base="${1:-$(git -C "$root" describe --tags --abbrev=0 --match 'v*' HEAD)}"
work="$(mktemp -d)"
trap 'git -C "$root" worktree remove --force "$work/base" >/dev/null 2>&1 || true; rm -rf "$work"' EXIT

git -C "$root" worktree add --detach --quiet "$work/base" "$base"

# has_package reports whether dir holds a Go package: a non-test .go file, not just a directory.
has_package() {
	[ -d "$1" ] && [ -n "$(find "$1" -maxdepth 1 -name '*.go' ! -name '*_test.go' -print -quit)" ]
}
# The base's list too, so dropping a package's line in the same change still counts as removing it.
lists=("$root/hack/apidiff/packages.txt")
[ -s "${lists[0]}" ] || { echo "hack/apidiff/packages.txt is missing or empty" >&2; exit 1; }
[ -f "$work/base/hack/apidiff/packages.txt" ] && lists+=("$work/base/hack/apidiff/packages.txt")
grep -hv '^#' "${lists[@]}" | sed '/^$/d' | sort -u >"$work/packages"
mapfile -t pkgs <"$work/packages"

for pkg in "${pkgs[@]}"; do
	has_package "$work/base/$pkg" || continue
	(cd "$work/base" && "$apidiff" -w "$work/${pkg//\//_}.export" "$core/$pkg")
done

status=0
for pkg in "${pkgs[@]}"; do
	export_file="$work/${pkg//\//_}.export"
	[ -f "$export_file" ] || continue
	if ! has_package "$root/$pkg"; then
		echo "::error::$pkg: package removed since $base"
		status=3
		continue
	fi
	out="$(cd "$root" && "$apidiff" -incompatible "$export_file" "$core/$pkg")"
	if [ -n "$out" ]; then
		echo "::error::$pkg: incompatible with $base"
		printf '%s\n' "$out" | sed 's/^/  /'
		status=3
	fi
done
[ "$status" -eq 0 ] && echo "No incompatible change since $base in ${#pkgs[@]} packages."
exit "$status"

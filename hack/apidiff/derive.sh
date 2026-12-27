#!/usr/bin/env bash
# Fails when a package other repositories compile against is missing from hack/apidiff/packages.txt, core's public Go API:
# what the downstream modules given import (production and test files, whatever their build constraint), what
# poseidon-build's generated programs import and what their */all compositions import. Usage: derive.sh <dir>...
set -euo pipefail
shopt -s inherit_errexit

core=github.com/RapidataAI/poseidon-core
root="$(cd "$(dirname "$0")/../.." && pwd)"
[ "$#" -gt 0 ] || { echo "usage: $0 <downstream go module dir>..." >&2; exit 2; }

direct_imports() {
	go list -f '{{join .Imports "\n"}}
{{join .TestImports "\n"}}
{{join .XTestImports "\n"}}' "$@"
}

used=$({
	for dir in "$@"; do
		abs="$(cd "$dir" && pwd)"
		(cd "$root" && go run ./hack/apidiff/imports "$abs")
	done
	generated=$(grep -o '"{{.Core.Path}}/[^"]*"' "$root/cmd/poseidon-build/generate.go" | tr -d '"' |
		sed "s#{{.Core.Path}}#$core#" | sort -u)
	printf '%s\n' "$generated"
	mapfile -t compositions < <(printf '%s\n' "$generated" | grep '/all$')
	(cd "$root" && direct_imports "${compositions[@]}")
} | grep "^$core/" | grep -v '/internal\(/\|$\)' | sed "s#^$core/##" | sort -u)
missing=$(comm -23 <(printf '%s\n' "$used") <(grep -v '^#' "$root/hack/apidiff/packages.txt" | sort -u))
[ -z "$missing" ] && { echo "Every package in use is in hack/apidiff/packages.txt."; exit 0; }
printf 'hack/apidiff/packages.txt lacks:\n%s\n' "$missing" >&2
exit 1

#!/usr/bin/env bash
# Reads a pull request's changed paths on stdin and prints which ci.yml jobs they can break, as <job>=true|false.
set -euo pipefail

files=$(cat)
any() { grep -qE "$1" <<<"$files" && echo true || echo false; }
anyBut() { grep -qvE "$1" <<<"$files" && echo true || echo false; }

if [ -z "$files" ] || grep -qE '^(\.github/workflows/ci\.yml|hack/ci-changes\.sh)$' <<<"$files"; then
  printf '%s=true\n' go backend frontend images
  exit 0
fi

# Go tests also read the dashboard's sources (gateway/modules/harnessnames_test.go), lint and the DB tests do not.
echo "go=$(anyBut '^(website/|docs/|[^/]+\.md$)')"
echo "backend=$(anyBut '^(website/|docs/|frontend/|[^/]+\.md$)')"
echo "frontend=$(any '^frontend/')"
# What the vessel images copy in; the platform and module images also copy the modules their Dockerfiles name.
compiled=$(grep -hoE '^COPY gateway/modules/[^ ]+' "$(dirname "$0")"/../{images/platform,gateway/modules/*/image}/Dockerfile | cut -d' ' -f2 | paste -sd'|' -)
echo "images=$(any "^(images/|vessel/|packs/|pkg/|internal/|cmd/poseidon-|$compiled|gateway/modules/[^/]+/image/|examples/org/|go\.(mod|sum)$|docker-bake\.hcl$|\.dockerignore$)")"

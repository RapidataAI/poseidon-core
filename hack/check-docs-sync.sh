#!/usr/bin/env bash
# Verifies the repository root's CLAUDE.md is still a symlink to AGENTS.md, so the
# two cannot drift. (A vessel's AGENTS.md is generated from pack rules by poseidon-init.)
set -euo pipefail

cd "$(dirname "$0")/.."

if [ ! -L CLAUDE.md ]; then
  echo "FAIL: CLAUDE.md is not a symlink to AGENTS.md."
  echo "      Restore it: rm -f CLAUDE.md && ln -s AGENTS.md CLAUDE.md"
  exit 1
fi
if [ "$(readlink CLAUDE.md)" != "AGENTS.md" ]; then
  echo "FAIL: CLAUDE.md points at $(readlink CLAUDE.md), not AGENTS.md."
  exit 1
fi
echo "docs-sync: OK (CLAUDE.md symlinks to AGENTS.md)"

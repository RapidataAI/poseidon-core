#!/usr/bin/env bash
# Verifies .env.example still lists exactly the environment variables the
# long-running binaries read.
#
# The file is the only inventory of the deployment's configuration surface —
# it drifts silently otherwise, because a new os.Getenv anywhere in gateway/ or
# operator/ is invisible until something is misconfigured in prod.
#
# Both directions are errors: an undocumented variable hides a knob, and a
# documented-but-unread one sends people chasing a setting that does nothing.
#
# Run from the repo root. Exits non-zero with the offending names. A deployment with modules of its own
# checks its env file the same way: ENV_EXAMPLE, CODE_DIRS, EXTRA_NAMES (read through an injected getenv) and
# BASE_ENV_EXAMPLE, whose names count as documented. LIST_READ=1 prints the names the code reads and exits.
set -euo pipefail

cd "$(dirname "$0")/.."

# Variables read through os.Getenv / os.LookupEnv / the envutil helpers, or any other
# Getenv method with a literal name (a feature module's moduleapi.Host.Getenv), and those a
# module's Manifest declares with a literal name (Settings' {Env: "NAME", ...), HostEnv, NamespaceEnv).
# Some reach the code through an injected getenv func (a ConfigFromEnv taking
# `func(string) string`, which is what keeps those configs testable), so they
# carry no literal os.Getenv call site and are added explicitly:
#   - db.ConfigFromEnv:          DATABASE_URL, DATABASE_DISABLE_AUTOMIGRATE
#   - runs.NewRegistry (write-runs module): the POSEIDON_RUN_* write-run configuration. The
#     credentials dir arrives through the same injected-getenv pattern, and the
#     per-capability scope allowlists are named by struct fields in the capability
#     registry rather than by call sites, so neither can be found by grep.
#   - obs.LevelFromEnv: POSEIDON_LOG_LEVEL, read through a named constant: the operator also has to
#     name it to forward the level onto the write-run sidecar, and one constant is
#     what keeps the reader and the forwarder on the same spelling.
#   - modhost.New: POSEIDON_MODULES_ENABLED, named by a constant and read
#     through the injected getenv the module host is built with.
#   - blobstore.ConfigFromEnv: POSEIDON_BLOB_BACKEND, POSEIDON_BLOB_BUCKET, POSEIDON_BLOB_FS_ROOT and the POSEIDON_S3_* connection.
in_code=$(mktemp)
in_file=$(mktemp)
trap 'rm -f "$in_code" "$in_file"' EXIT

env_example=${ENV_EXAMPLE:-.env.example}
core_extra_names="
DATABASE_URL
DATABASE_DISABLE_AUTOMIGRATE
POSEIDON_LOG_LEVEL
POSEIDON_MODULES_ENABLED
POSEIDON_RUNNER_CONNECTORS
POSEIDON_RUN_CREDENTIALS_DIR:gateway/modules/write-runs
POSEIDON_RUN_MONGO_WRITE_DBS:pkg/writerunsapi/providers/mongo
POSEIDON_RUN_GCS_WRITE_BUCKETS:pkg/writerunsapi/providers/gcs
POSEIDON_S3_ENDPOINT
POSEIDON_S3_REGION
POSEIDON_S3_FORCE_PATH_STYLE
POSEIDON_S3_ACCESS_KEY_ID
POSEIDON_S3_SECRET_ACCESS_KEY
POSEIDON_S3_CA_FILE
POSEIDON_BLOB_BACKEND
POSEIDON_BLOB_BUCKET
POSEIDON_BLOB_FS_ROOT
"
# A NAME:<dir> extra counts only while <dir>, the code reading it, is in the tree.
# shellcheck disable=SC2086 # CODE_DIRS and the name lists split on whitespace.
{
  grep -rhoE '(Getenv|os\.LookupEnv|envutil\.(String|Bool|BoolDefault|StringSlice|Int32|Int|Duration))\("[A-Z_0-9]+"' \
    --include='*.go' ${CODE_DIRS:-gateway/ operator/ pkg/} | grep -oE '"[A-Z_0-9]+"' | tr -d '"'
  grep -rhoE '\{Env: +"[A-Z_0-9]+"|(HostEnv|NamespaceEnv): +\[\]string\{[^}]*\}' --include='*.go' --exclude='*_test.go' ${CODE_DIRS:-gateway/ operator/ pkg/} |
    grep -oE '"[A-Z_0-9]+"' | tr -d '"' || true
  for extra in ${EXTRA_NAMES:-$core_extra_names}; do
    if [[ $extra != *:* || -d ${extra#*:} ]]; then echo "${extra%%:*}"; fi
  done
} | sort -u > "$in_code"
if [ -n "${LIST_READ:-}" ]; then cat "$in_code"; exit 0; fi

grep -oE '^[A-Z_0-9]+=' "$env_example" | tr -d '=' | sort -u > "$in_file"
in_base=$(mktemp)
trap 'rm -f "$in_code" "$in_file" "$in_base"' EXIT
[ -z "${BASE_ENV_EXAMPLE:-}" ] || grep -oE '^[A-Z_0-9]+=' "$BASE_ENV_EXAMPLE" | tr -d '=' | sort -u > "$in_base"

fail=0

undocumented=$(comm -13 "$in_file" "$in_code" | comm -23 - "$in_base")
if [ -n "$undocumented" ]; then
  echo "FAIL: read by a binary but missing from $env_example:"
  # shellcheck disable=SC2001  # per-line indent; parameter expansion has no ^
  echo "$undocumented" | sed 's/^/      /'
  fail=1
fi

unread=$(comm -23 "$in_file" "$in_code")
if [ -n "$unread" ]; then
  echo "FAIL: listed in $env_example but no longer read by any binary:"
  # shellcheck disable=SC2001  # per-line indent; parameter expansion has no ^
  echo "$unread" | sed 's/^/      /'
  fail=1
fi

if [ "$fail" -eq 0 ]; then
  echo "env-example: OK ($(wc -l < "$in_code" | tr -d ' ') variables documented)"
fi
exit "$fail"

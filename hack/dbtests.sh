#!/usr/bin/env bash
# Runs every Go package with DB-backed tests in parallel, each on its own database cloned
# from a single core-migrated template: packages share fixture identities and must not interleave.
#
# A package is DB-backed when its tests name POSEIDON_TEST_DATABASE_URL or open the database
# through dbtest.OpenDB, pkg/moduleapi/moduletest, moduletree.CheckDatabase, or
# servertest.OpenCore — so a feature module's DB tests are found without naming it.
#
# Needs POSEIDON_TEST_DATABASE_URL (used as a prefix for disposable template + clone DBs) and psql;
# PGPASSWORD may carry the password. Arguments narrow the run to those package dirs.
set -euo pipefail

cd "$(dirname "$0")/.."

url=${POSEIDON_TEST_DATABASE_URL:?set POSEIDON_TEST_DATABASE_URL to a disposable database}
base=${url%%\?*}
suffix=${url#"$base"}
prefix=${base%/*}
dbname=${base##*/}
admin="${prefix}/postgres${suffix}"

# Keep template/clone names within Postgres's 63-byte identifier limit.
dbprefix=$(printf '%s' "$dbname" | cut -c1-48)
tpldb="${dbprefix}_tpl"
tpl_url="${prefix}/${tpldb}${suffix}"

if [ "$#" -gt 0 ]; then
  pkgs="$*"
else
  pkgs=$(grep -rlE --include='*_test.go' --exclude-dir=node_modules \
    'POSEIDON_TEST_DATABASE_URL|dbtest\.OpenDB\(|moduletest\.(Database|Migrate)\(|moduletest\.DatabaseURLEnv|moduletree\.CheckDatabase\(|servertest\.OpenCore\(' . |
    xargs -n1 dirname | sed 's|^\./||' | grep -v '^gateway/testdb$' | sort -u)
fi
[ -n "$pkgs" ] || { echo "no DB-backed test packages found" >&2; exit 1; }

detect_cpus() {
  if command -v nproc >/dev/null 2>&1; then
    nproc
  elif command -v sysctl >/dev/null 2>&1 && sysctl -n hw.ncpu >/dev/null 2>&1; then
    sysctl -n hw.ncpu
  elif command -v getconf >/dev/null 2>&1 && getconf _NPROCESSORS_ONLN >/dev/null 2>&1; then
    getconf _NPROCESSORS_ONLN
  else
    echo 4
  fi
}

jobs=${DBTESTS_JOBS:-}
if [ -z "$jobs" ]; then
  jobs=$(detect_cpus)
  [ "$jobs" -gt 4 ] && jobs=4
fi
case "$jobs" in
  ''|*[!0-9]*|0) echo "DBTESTS_JOBS must be a positive integer, got: $jobs" >&2; exit 2 ;;
esac

tmpdir=$(mktemp -d "${TMPDIR:-/tmp}/poseidon-dbtests.XXXXXX")
cloned_dbs=()

cleanup() {
  local db
  for db in "${cloned_dbs[@]+"${cloned_dbs[@]}"}" "$tpldb"; do
    psql "$admin" -q -c "DROP DATABASE IF EXISTS \"$db\" WITH (FORCE);" >/dev/null 2>&1 || true
  done
  rm -rf "$tmpdir"
}
trap cleanup EXIT

psql "$admin" -q -v ON_ERROR_STOP=1 \
  -c "DROP DATABASE IF EXISTS \"$tpldb\" WITH (FORCE);" \
  -c "CREATE DATABASE \"$tpldb\";" >/dev/null

if ! POSEIDON_TEST_DATABASE_URL="$tpl_url" go test -count=1 ./gateway/testdb -run '^TestSeedTemplate$' >"$tmpdir/seed.out" 2>&1; then
  cat "$tmpdir/seed.out"
  exit 1
fi

# Wait synchronously for any lingering seed backend to exit before CREATE DATABASE ... TEMPLATE.
psql "$admin" -q -v ON_ERROR_STOP=1 \
  -c "SELECT pg_terminate_backend(pid, 5000) FROM pg_stat_activity WHERE datname = '$tpldb' AND pid <> pg_backend_pid();" >/dev/null

pkg_list=()
idx=0
manifest="$tmpdir/manifest.tsv"
: >"$manifest"

for pkg in $pkgs; do
  idx=$((idx + 1))
  pkgdb="${dbprefix}_p${idx}"
  pkgurl="${prefix}/${pkgdb}${suffix}"
  cloned_dbs+=("$pkgdb")
  pkg_list+=("$pkg")
  psql "$admin" -q -v ON_ERROR_STOP=1 \
    -c "DROP DATABASE IF EXISTS \"$pkgdb\" WITH (FORCE);" \
    -c "CREATE DATABASE \"$pkgdb\" TEMPLATE \"$tpldb\";" >/dev/null
  printf '%s\0%s\0%s\0%s\0' "$idx" "$pkg" "$pkgurl" "$tmpdir" >>"$manifest"
done

# Run per-package tests in parallel (POSIX/macOS bash 3.2 compatible, no wait -n).
# shellcheck disable=SC2016
xargs -0 -P "$jobs" -n 4 bash -euo pipefail -c '
  idx="$1"; pkg="$2"; pkgurl="$3"; outdir="$4"
  mod="$pkg"
  until [ -f "$mod/go.mod" ] || [ "$mod" = . ]; do mod=$(dirname "$mod"); done
  rel=${pkg#"$mod"}
  if POSEIDON_TEST_DATABASE_URL="$pkgurl" go -C "$mod" test -count=1 "./${rel#/}" >"$outdir/$idx.out" 2>&1; then
    echo 0 >"$outdir/$idx.rc"
  else
    echo 1 >"$outdir/$idx.rc"
  fi
' _ <"$manifest"

failed=""
idx=0
for pkg in "${pkg_list[@]}"; do
  idx=$((idx + 1))
  [ "${GITHUB_ACTIONS:-}" = true ] && echo "::group::db tests: $pkg"
  cat "$tmpdir/$idx.out"
  if [ "$(cat "$tmpdir/$idx.rc")" != "0" ]; then
    failed="$failed $pkg"
  fi
  [ "${GITHUB_ACTIONS:-}" = true ] && echo "::endgroup::"
done

if [ -n "$failed" ]; then
  echo "FAIL:$failed" >&2
  exit 1
fi
echo "dbtests: OK (${#pkg_list[@]} packages)"

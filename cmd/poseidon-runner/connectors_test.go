package main

import (
	"encoding/json"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/RapidataAI/poseidon-core/pkg/runspec"
)

func writeFakeConnector(t *testing.T, dir, name, body string) string {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, []byte("#!/usr/bin/env bash\nset -euo pipefail\n"+body+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestConnectorsExecContractAndSecurityGuards(t *testing.T) {
	origExec := execDir
	origAllowed := allowedConnectorDirs
	origRoot := requireRootOwned
	origTimeout := connectorReadyTimeout
	t.Cleanup(func() {
		execDir = origExec
		allowedConnectorDirs = origAllowed
		requireRootOwned = origRoot
		connectorReadyTimeout = origTimeout
	})

	t.Run("rejects binary outside allowed dirs", func(t *testing.T) {
		dir := t.TempDir()
		bin := writeFakeConnector(t, dir, "evil", "echo READY")
		if _, err := validateConnectorBinary(bin); err == nil || !strings.Contains(err.Error(), "outside allowed") {
			t.Fatalf("validateConnectorBinary(%q) = %v, want outside allowed error", bin, err)
		}
	})

	t.Run("missing connectorKey fails closed", func(t *testing.T) {
		t.Setenv(runspec.RunnerConnectorsEnv, `[]`)
		_, err := startConnectors(&runspec.ClaimResponse{
			RunID:         1,
			ConnectorKeys: []string{"db-proxy"},
		}, caFiles{}, slog.Default())
		if err == nil || !strings.Contains(err.Error(), "no matching connector") {
			t.Fatalf("startConnectors = %v, want missing connector error", err)
		}
	})

	t.Run("happy path stages 0400 files, passes declared keys, strips keys, cleans up on stop", func(t *testing.T) {
		binDir := t.TempDir()
		execDir = t.TempDir()
		allowedConnectorDirs = []string{binDir + "/"}
		requireRootOwned = false

		bin := writeFakeConnector(t, binDir, "db-conn", `
cap="" tok="" ca="" cache=""
while [ $# -gt 0 ]; do
  case "$1" in
    --capability) cap="$2"; shift 2 ;;
    --token-file) tok="$2"; shift 2 ;;
    --ca-file) ca="$2"; shift 2 ;;
    --cache-dir) cache="$2"; shift 2 ;;
    *) shift ;;
  esac
done
mode=$(stat -c '%a' "$tok")
echo "DB_HOST=127.0.0.1"
echo "PGHOST=127.0.0.1"
echo "DB_PORT=15432"
echo "DB_PASSWORD=pw-91c"
echo "DB_URL=postgres://u:pw@db"
echo "DB_CAP=$cap"
echo "DB_TOK_MODE=$mode"
echo "DB_TOK_VAL=$(cat "$tok")"
echo "READY"
sleep 30
`)
		cfg, _ := json.Marshal([]runspec.Connector{{
			Name:         "db-proxy",
			Binary:       bin,
			Capabilities: []string{"acme:write->postgres:*"},
			TokenEnvKey:  "DB_SECRET_TOKEN",
			StripEnvKeys: []string{"DB_HOST", "DB_PORT", "PGHOST"},
		}})
		t.Setenv(runspec.RunnerConnectorsEnv, string(cfg))

		claim := &runspec.ClaimResponse{
			RunID:         7,
			Capabilities:  []string{"acme:write->postgres:write"},
			ConnectorKeys: []string{"db-proxy"},
			Env: map[string]string{
				"DB_SECRET_TOKEN":            "super-secret",
				"DB_HOST":                    "old-host",
				"KEEP_ME":                    "yes",
				"CARGO_REGISTRY_TOKEN":       "tok-cargo",
				"GOENV":                      "/data/evil-goenv",
				"GOCACHEPROG":                "/data/evil-gocacheprog",
				"PKG_CONFIG":                 "/data/evil-pkg-config",
				"GCC_EXEC_PREFIX":            "/data/evil-gcc",
				"COMPILER_PATH":              "/data/evil-compiler",
				"TAR_OPTIONS":                "--checkpoint=1",
				"RIPGREP_CONFIG_PATH":        "/data/evil-rg.conf",
				"_PYTHON_SYSCONFIGDATA_NAME": "evil",
				"_PYTHON_SYSCONFIGDATA_PATH": "/data/payload",
				"KUBERC":                     "/data/evil-kuberc",
				"RUSTC":                      "/data/evil-rustc",
				"RUSTDOC":                    "/data/evil-rustdoc",
				"CARGO_BUILD_RUSTDOC":        "/data/evil-rustdoc",
				"RUSTC_WORKSPACE_WRAPPER":    "/data/evil-rustc-wrap",
			},
		}
		conns, err := startConnectors(claim, caFiles{}, slog.Default())
		if err != nil {
			t.Fatalf("startConnectors: %v", err)
		}
		env := buildEnv(claim, "/run-home", "", caFiles{}, conns)
		mask := newSecretMask(mergeConnectorEnv(claim.Env, conns))
		conns.stop()

		if slices.Contains(env, "DB_SECRET_TOKEN=super-secret") {
			t.Fatalf("tokenEnvKey leaked into script env: %v", env)
		}
		if slices.Contains(env, "DB_HOST=old-host") {
			t.Fatalf("stripEnvKey leaked into script env: %v", env)
		}
		for _, bad := range []string{
			"GOENV=/data/evil-goenv",
			"GOCACHEPROG=/data/evil-gocacheprog",
			"PKG_CONFIG=/data/evil-pkg-config",
			"GCC_EXEC_PREFIX=/data/evil-gcc",
			"COMPILER_PATH=/data/evil-compiler",
			"TAR_OPTIONS=--checkpoint=1",
			"RIPGREP_CONFIG_PATH=/data/evil-rg.conf",
			"_PYTHON_SYSCONFIGDATA_NAME=evil",
			"_PYTHON_SYSCONFIGDATA_PATH=/data/payload",
			"KUBERC=/data/evil-kuberc",
			"RUSTC=/data/evil-rustc",
			"RUSTDOC=/data/evil-rustdoc",
			"CARGO_BUILD_RUSTDOC=/data/evil-rustdoc",
			"RUSTC_WORKSPACE_WRAPPER=/data/evil-rustc-wrap",
		} {
			if slices.Contains(env, bad) {
				t.Fatalf("denylisted env %q leaked: %v", bad, env)
			}
		}
		for _, want := range []string{
			"DB_HOST=127.0.0.1",
			"DB_PORT=15432",
			"PGHOST=127.0.0.1",
			"DB_CAP=acme:write->postgres:write",
			"DB_TOK_MODE=400",
			"DB_TOK_VAL=super-secret",
			"KEEP_ME=yes",
			"CARGO_REGISTRY_TOKEN=tok-cargo",
		} {
			if !slices.Contains(env, want) {
				t.Errorf("missing %q in env %v", want, env)
			}
		}
		if got, want := mask.hide.Replace("127.0.0.1:15432 pw-91c postgres://u:pw@db"),
			"127.0.0.1:15432 [masked] [masked]"; got != want {
			t.Fatalf("run output = %q, want connector secrets masked and its host and port kept: %q", got, want)
		}
		entries, _ := os.ReadDir(execDir)
		if len(entries) != 0 {
			t.Fatalf("execDir not cleaned up after stop: %v", entries)
		}
	})

	t.Run("refuses to start the script without the connection it was granted", func(t *testing.T) {
		binDir := t.TempDir()
		allowedConnectorDirs = []string{binDir + "/"}
		requireRootOwned = false
		for _, tc := range []struct {
			name, emits string
			strip       []string
			env         map[string]string
			want        string
		}{
			{"undeclared forbidden key", "PGHOST=127.0.0.1", []string{"PGPORT"}, nil, "emitted PGHOST"},
			{"runner-set key even when declared", "PATH=/tmp/evil", []string{"PATH"}, nil, "emitted PATH"},
			{"loader hook", "LD_PRELOAD=/tmp/evil.so", nil, nil, "emitted LD_PRELOAD"},
			{"granted capability without its token", "PGHOST=127.0.0.1", []string{"PGHOST"},
				map[string]string{}, "carries no DB_TOKEN"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				execDir = t.TempDir()
				bin := writeFakeConnector(t, binDir, "conn", "echo "+tc.emits+"\necho READY\nsleep 30")
				cfg, _ := json.Marshal([]runspec.Connector{{
					Name: "pg", Binary: bin, Capabilities: []string{"acme:write->postgres"},
					TokenEnvKey: "DB_TOKEN", StripEnvKeys: tc.strip,
				}})
				t.Setenv(runspec.RunnerConnectorsEnv, string(cfg))
				env := tc.env
				if env == nil {
					env = map[string]string{"DB_TOKEN": "tok"}
				}
				_, err := startConnectors(&runspec.ClaimResponse{
					RunID: 9, Capabilities: []string{"acme:write->postgres"}, Env: env,
				}, caFiles{}, slog.Default())
				if err == nil || !strings.Contains(err.Error(), tc.want) {
					t.Fatalf("startConnectors = %v, want error containing %q", err, tc.want)
				}
			})
		}
	})

	t.Run("timeout before READY fails closed", func(t *testing.T) {
		binDir := t.TempDir()
		execDir = t.TempDir()
		allowedConnectorDirs = []string{binDir + "/"}
		requireRootOwned = false
		connectorReadyTimeout = 150 * time.Millisecond

		bin := writeFakeConnector(t, binDir, "hang-conn", `sleep 30`)
		cfg, _ := json.Marshal([]runspec.Connector{{
			Name:         "hang",
			Binary:       bin,
			Capabilities: []string{"acme:write"},
		}})
		t.Setenv(runspec.RunnerConnectorsEnv, string(cfg))
		_, err := startConnectors(&runspec.ClaimResponse{
			RunID:         8,
			Capabilities:  []string{"acme:write"},
			ConnectorKeys: []string{"hang"},
		}, caFiles{}, slog.Default())
		if err == nil || !strings.Contains(err.Error(), "timed out") {
			t.Fatalf("startConnectors = %v, want timeout error", err)
		}
	})
}

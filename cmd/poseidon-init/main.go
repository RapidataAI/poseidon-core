// Command poseidon-init is the in-pod init helper for the vessel image.
//
// Stages:
//   - boot: packs → MCP → memory → agent config and the harness's render-settings in one process, run by
//     vessel/entrypoint.sh (see boot.go).
//   - env: rewrite /run/poseidon/env from GET /agent/secrets and re-render MCP servers, run by poseidon-secret.
//   - refresh: re-pin to the owner's newest packs, then packs → secrets → MCP (refresh.go).
//   - memory [--wait]: two-way sync of the agent's memory directory with the owner's copy, run by the
//     Stop hook and, waiting for any sync in flight, by the preStop checkpoint.
//   - emit-otel: export NDJSON harness log events over OTLP/gRPC (otel_emit.go).
//   - doctor: check the pod image against the poseidon-platform contract and write modules.env (doctor.go).
//   - lint-module: check a module vessel image's tree before release (lint_module.go).
//   - harness-field <id>|--all <key>: a harness.json field for the shell scripts (harnessdir.go).
//   - frontmatter <key> <file>...: a SKILL.md frontmatter field for the shell scripts (frontmatter.go).
//   - event <event>: a harness's canonical event, as poseidon-event (event.go); event-async is its detached half.
package main

import (
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"time"
)

func main() {
	if len(os.Args) < 2 {
		fmt.Fprintln(os.Stderr, "usage: poseidon-init "+
			"<boot|env|refresh|memory|emit-otel|doctor|lint-module|harness-field|frontmatter|event|doc-loaded|"+
			"audit-proxy|copy-platform|pause>")
		os.Exit(2)
	}

	switch stage := os.Args[1]; stage {
	case "copy-platform":
		os.Exit(runCopyPlatform(os.Args[2:]))
	case "pause":
		os.Exit(runPause())
	case "emit-otel":
		os.Exit(runEmitOTel(os.Args[2:]))
	case "doctor":
		os.Exit(runDoctor())
	case "lint-module":
		os.Exit(runLintModule(os.Args[2:]))
	case "harness-field":
		os.Exit(runHarnessFieldCmd(os.Args[2:], os.Stdout))
	case "frontmatter":
		os.Exit(runFrontmatterCmd(os.Args[2:], os.Stdout))
	case "event":
		runEventCmd(os.Args[2:], os.Stdin, os.Stdout)
	case "doc-loaded":
		runDocLoadedCmd(os.Stdin)
	case "event-async":
		runEventAsyncCmd(os.Args[2:], os.Stdin)
	case "env":
		n, err := refreshEnv(&http.Client{Timeout: 10 * time.Second})
		if err != nil {
			slog.Error("poseidon-init: env refresh failed", "error", err)
			os.Exit(1)
		}
		// A secret can satisfy or drop a server's `requires`; the Stop hook respawns onto the harness's new MCP config.
		fmt.Printf("%d secrets in %s\n", n, envFilePath())
		if _, err := mcpConfig(); err != nil {
			slog.Error("poseidon-init: MCP servers not re-rendered", "error", err)
			os.Exit(1)
		}
	case "refresh":
		if err := refreshAll(); err != nil {
			slog.Error("poseidon-init: refresh failed", "error", err)
			os.Exit(1)
		}
	case "memory":
		mc := memoryConfigFromEnv()
		mc.wait = len(os.Args) > 2 && os.Args[2] == "--wait"
		if err := syncMemory(mc, &http.Client{Timeout: 20 * time.Second}); err != nil {
			slog.Warn("poseidon-init: memory sync failed", "error", err)
			os.Exit(1)
		}
	case "audit-proxy":
		os.Exit(runAuditProxy(os.Args[2:]))
	case "boot":
		if err := bootAll(); err != nil {
			slog.Error("poseidon-init: boot failed", "error", err)
			os.Exit(1)
		}
	default:
		fmt.Fprintf(os.Stderr, "poseidon-init: unknown stage %q\n", stage)
		os.Exit(2)
	}
}

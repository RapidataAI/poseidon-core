// Command poseidon-claude is the claude harness directory's helper in the pod:
//   - boot | refresh: its render-settings. Reads poseidon-init's agent config on stdin and writes Claude
//     Code's settings, state and context; refresh lays out the context only, the pane being up.
//   - render-mcp: its render-mcp. Reads the MCP servers (JSON) on stdin and writes the workspace's .mcp.json.
//   - dialog-parse [<session-key>]: reads a captured pane on stdin and prints the /agent/question body for
//     the dialog on it; exit 1 when there is none (poseidon-dialog-relay.sh).
package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"

	"github.com/RapidataAI/poseidon-core/gateway/modules/claude/dialog"
	"github.com/RapidataAI/poseidon-core/gateway/modules/claude/settings"
	"github.com/RapidataAI/poseidon-core/pkg/agentconfig"
	"github.com/RapidataAI/poseidon-core/pkg/mcpspec"
)

func main() {
	env := settings.EnvFrom(os.Getenv)
	switch stage := append(os.Args[1:], "boot")[0]; stage {
	case "boot", "refresh":
		var cfg agentconfig.Config
		if err := json.NewDecoder(os.Stdin).Decode(&cfg); err != nil {
			exitWith(fmt.Errorf("agent config: %w", err))
		}
		render := settings.Render
		if stage == "refresh" {
			render = settings.RenderContext
		}
		exitWith(render(cfg, env))
	case "render-mcp":
		var servers []mcpspec.Server
		if err := json.NewDecoder(os.Stdin).Decode(&servers); err != nil {
			exitWith(fmt.Errorf("MCP servers: %w", err))
		}
		exitWith(settings.RenderMCP(servers, env))
	case "dialog-parse":
		var sessionKey string
		if len(os.Args) > 2 {
			sessionKey = os.Args[2]
		}
		err := dialog.Parse(os.Stdin, os.Stdout, sessionKey)
		if errors.Is(err, dialog.ErrNoDialog) {
			os.Exit(1)
		}
		if err != nil {
			os.Exit(2)
		}
	default:
		fmt.Fprintln(os.Stderr, "usage: poseidon-claude <boot|refresh|render-mcp|dialog-parse [<session-key>]> < input")
		os.Exit(2)
	}
}

func exitWith(err error) {
	if err != nil {
		fmt.Fprintf(os.Stderr, "poseidon-claude: %v\n", err)
		os.Exit(1)
	}
}

package settings

import (
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/RapidataAI/poseidon-core/pkg/mcpspec"
)

// RenderMCP writes the workspace's .mcp.json for servers, keeping each ${VAR} for Claude Code to expand
// at load; with no servers it removes the file.
func RenderMCP(servers []mcpspec.Server, env Env) error {
	path := filepath.Join(env.DataDir, "workspace", ".mcp.json")
	if len(servers) == 0 {
		if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		return nil
	}
	out, err := marshalMCP(servers)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	return os.WriteFile(path, out, 0o644)
}

func marshalMCP(servers []mcpspec.Server) ([]byte, error) {
	obj := map[string]map[string]any{}
	for _, s := range servers {
		e := map[string]any{}
		if s.URL != "" {
			e["type"], e["url"] = s.Type, s.URL
			if len(s.Headers) > 0 {
				e["headers"] = s.Headers
			}
		} else {
			e["command"] = s.Command
			if len(s.Args) > 0 {
				e["args"] = s.Args
			}
			if len(s.Env) > 0 {
				e["env"] = s.Env
			}
		}
		obj[s.ID] = e
	}
	out, err := json.MarshalIndent(map[string]any{"mcpServers": obj}, "", "  ")
	return append(out, '\n'), err
}

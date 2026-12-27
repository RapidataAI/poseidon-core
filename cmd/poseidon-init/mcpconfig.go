package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sort"
	"strings"

	"github.com/RapidataAI/poseidon-core/pkg/mcpspec"
	"github.com/RapidataAI/poseidon-core/pkg/runspec"
)

// mcpConfig wires the MCP servers the pinned packs ship (mcp/<id>.yaml, chosen by assemble into
// packs.json): the harness directory's render-mcp gets them, ${VAR} references kept, credentials never.
// It also writes the env file the entrypoint sources.
//
// Returns whether any MCP server is configured (auto-approve); a failed render-mcp returns errMCPRenderFailed,
// with auto-approve off. Concurrent runs (boot, env, refresh) take turns on one lock.
func mcpConfig() (autoApprove bool, err error) {
	dataDir := getenvDefault("DATA_DIR", runspec.DataDir)
	workspace := filepath.Join(dataDir, "workspace")
	if err := os.MkdirAll(workspace, 0o755); err != nil {
		return false, err
	}
	if err := os.MkdirAll(filepath.Join(dataDir, ".poseidon"), 0o755); err != nil {
		return false, err
	}
	unlock, ok := lockFile(filepath.Join(dataDir, ".poseidon", "mcp.lock"), true)
	if !ok {
		return false, fmt.Errorf("MCP config lock not taken")
	}
	defer unlock()

	shellEnv := map[string]string{}
	vars := map[string]string{"POSEIDON_GATEWAY_URL": strings.TrimRight(os.Getenv("POSEIDON_GATEWAY_URL"), "/")}
	var servers []mcpspec.Server
	st := pinnedStatus(dataDir)
	pinned := pinnedServers(st)
	for _, s := range append(pinned, moduleServers(st, pinned)...) {
		if !s.Enabled(os.Getenv) {
			continue
		}
		if s.Auth == mcpspec.AuthOAuth {
			if vars["POSEIDON_GATEWAY_URL"] == "" {
				continue
			}
			s = s.Proxied()
		}
		if s.Command != "" {
			if _, e := exec.LookPath(s.Command); e != nil {
				slog.Warn("poseidon-init: MCP server command not on PATH; server left out", "server", s.ID, "command", s.Command)
				continue
			}
		}
		servers = append(servers, s)
	}
	for i := range servers {
		servers[i] = servers[i].Expand(vars)
	}

	harness := os.Getenv("POSEIDON_HARNESS")
	state := mcpRendered
	var renderErr error
	switch err := renderHarnessMCP(harness, servers); {
	case errors.Is(err, errNoHarnessScript):
		state = mcpUnsupported
		if len(servers) > 0 {
			slog.Warn("poseidon-init: the harness ships no render-mcp; it starts without its MCP servers",
				"harness", harness, "count", len(servers))
		}
	case err != nil:
		state = mcpFailed
		renderErr = fmt.Errorf("%w: %w", errMCPRenderFailed, err)
		slog.Error("poseidon-init: MCP config for the harness not written; servers it rendered before may still be live",
			"harness", harness, "error", err, "maybeStale", lastRenderedServerIDs(dataDir))
	}
	if err := recordMCPState(dataDir, state, servers); err != nil {
		return false, err
	}
	autoApprove = state == mcpRendered && len(servers) > 0

	// In-process state for a later wizardSkip/settings in the same boot.
	shellEnv["POSEIDON_MCP_AUTO_APPROVE"] = fmt.Sprintf("%t", autoApprove)
	for k, v := range shellEnv {
		_ = os.Setenv(k, v)
	}
	if err := writeEnvFile(filepath.Join(dataDir, ".poseidon-boot.env"), shellEnv); err != nil {
		return autoApprove, err
	}
	slog.Info("poseidon-init: MCP servers", "state", state, "harness", harness, "count", len(servers),
		"autoApprove", autoApprove)
	return autoApprove, renderErr
}

// errMCPRenderFailed is a harness's render-mcp that exited non-zero: the last revision stays, auto-approve is off.
var errMCPRenderFailed = errors.New("render-mcp failed")

// lastRenderedServerIDs are the servers of the last successful render, which a harness may still have configured.
func lastRenderedServerIDs(dataDir string) []string {
	var last []mcpspec.Server
	b, _ := os.ReadFile(filepath.Join(dataDir, ".poseidon", mcpRevisionFile))
	_ = json.Unmarshal(b, &last)
	ids := make([]string, len(last))
	for i, s := range last {
		ids[i] = s.ID
	}
	return ids
}

// What became of the servers handed to the harness's render-mcp, as recordMCPState writes it.
const (
	mcpRendered    = "rendered"
	mcpUnsupported = "unsupported" // the harness ships no render-mcp, so its agent gets no MCP servers
	mcpFailed      = "failed"
)

// mcpStateFile holds the last state; mcpRevisionFile the servers last rendered, which poseidon-launch-mark
// hashes so a pane relaunches onto a changed set on any harness. Both are under DATA_DIR/.poseidon.
const (
	mcpStateFile    = "mcp-state"
	mcpRevisionFile = "mcp-servers.json"
)

// recordMCPState writes state, and the servers on a render: a failed one leaves the last revision, an
// unsupported harness none.
func recordMCPState(dataDir, state string, servers []mcpspec.Server) error {
	dir := filepath.Join(dataDir, ".poseidon")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(dir, mcpStateFile), []byte(state+"\n"), 0o644); err != nil {
		return err
	}
	rev := filepath.Join(dir, mcpRevisionFile)
	switch state {
	case mcpUnsupported:
		if err := os.Remove(rev); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	case mcpRendered:
		b, err := json.Marshal(append([]mcpspec.Server{}, servers...))
		if err != nil {
			return err
		}
		return writeFileAtomic(rev, string(b))
	}
	return nil
}

// pinnedStatus is what assemble left in packs.json; empty without one.
func pinnedStatus(dataDir string) status {
	var st status
	if b, err := os.ReadFile(filepath.Join(dataDir, ".poseidon", "packs.json")); err == nil {
		_ = json.Unmarshal(b, &st)
	}
	return st
}

// pinnedServers parses the mcp/<id>.yaml files assemble chose; a bad file is skipped, not fatal.
func pinnedServers(st status) []mcpspec.Server {
	var out []mcpspec.Server
	for _, m := range st.MCP {
		raw, err := os.ReadFile(m.Path)
		if err == nil {
			var s mcpspec.Server
			if s, err = mcpspec.ParseLenient(m.ID, raw); err == nil {
				out = append(out, s)
				continue
			}
		}
		slog.Warn("poseidon-init: MCP server file unusable; server left out", "server", m.ID, "pack", m.Pack, "error", err)
	}
	return out
}

func getenvDefault(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}

// writeEnvFile writes `export KEY='value'` lines for the entrypoint to source.
// Values are single-quoted; the values here (paths, hex token) do
// not contain single quotes.
func writeEnvFile(path string, env map[string]string) error {
	keys := make([]string, 0, len(env))
	for k := range env {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var b strings.Builder
	for _, k := range keys {
		fmt.Fprintf(&b, "export %s='%s'\n", k, env[k])
	}
	return os.WriteFile(path, []byte(b.String()), 0o600)
}

// moduleServers are the mounted modules' MCP servers; a pack's server of the same id replaces the module's,
// and a profiled vessel runs only those its profile names.
func moduleServers(st status, pinned []mcpspec.Server) []mcpspec.Server {
	mods, err := loadModules()
	if err != nil {
		slog.Warn("poseidon-init: modules unreadable; their MCP servers left out", "error", err)
		return nil
	}
	var out []mcpspec.Server
	for _, m := range mods {
		for _, s := range m.Servers {
			// A profiled vessel fails closed even without its packs.json (POSEIDON_VESSEL_PROFILE).
			if (st.Profiled || moduleExtrasOff()) && !slices.Contains(st.ProfileMCP, s.ID) {
				continue
			}
			if slices.ContainsFunc(pinned, func(p mcpspec.Server) bool { return p.ID == s.ID }) {
				slog.Info("poseidon-init: a pack's MCP server replaces the module's", "server", s.ID, "module", m.Spec.ID)
				continue
			}
			out = append(out, s)
		}
	}
	return out
}

package main

import (
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"time"
)

// refreshAll brings a running pod onto its owner's newest packs and secrets: a pack the agent
// just published (an mcp/<id>.yaml, a skill) and keys set in Settings. render-settings refresh lays out
// context only; the pane's Stop hook respawns the agent onto the new MCP config and env file.
func refreshAll() error {
	sc := snapshotConfigFromEnv()
	client := &http.Client{Timeout: 15 * time.Second}
	if err := repin(sc, client); err != nil {
		return err
	}
	ac := assembleConfigFromEnv()
	snap, err := fetchSnapshot(sc, client)
	var lay layout
	if err == nil {
		lay, err = assemble(ac, snap, gatewayBundle(sc, bundleRoot(ac.dataDir), client))
	}
	if err != nil {
		return fmt.Errorf("assemble: %w", err)
	}
	if _, err := refreshEnv(client); err != nil {
		slog.Warn("poseidon-init: secrets not refreshed", "error", err)
	}
	_, mcpErr := mcpConfig()
	if mcpErr != nil && !errors.Is(mcpErr, errMCPRenderFailed) {
		return fmt.Errorf("mcp-config: %w", mcpErr)
	}
	if mcpErr != nil {
		mcpErr = fmt.Errorf("mcp-config: %w", mcpErr)
	}
	return errors.Join(installAgentConfig(ac.dataDir, snap, lay, "refresh"), mcpErr)
}

func repin(sc snapshotConfig, client *http.Client) error {
	if sc.gatewayURL == "" || sc.token == "" || sc.vessel == "" {
		return fmt.Errorf("no gateway wiring")
	}
	req, err := http.NewRequest(http.MethodPost, strings.TrimRight(sc.gatewayURL, "/")+"/agent/snapshot", nil)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+sc.token)
	req.Header.Set("X-Poseidon-Vessel", sc.vessel)
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusNotFound {
		return fmt.Errorf("POST /agent/snapshot: %s", resp.Status)
	}
	return nil
}

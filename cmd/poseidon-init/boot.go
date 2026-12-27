package main

import (
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/RapidataAI/poseidon-core/pkg/packs"
)

// bootAll runs the config stages in one process: packs (blocking until the required org pack is in
// place) beside the secrets env file and memory, then repo clones beside MCP, then the harness's
// render-settings. One exec on purpose: on a contended node each poseidon-init start pays a process-start tax.
func bootAll() error {
	// The running harness's harness.json must read; another installed one only adds to the unions it is skipped from.
	if _, err := runningHarnessManifest(os.Getenv("POSEIDON_HARNESS")); err != nil {
		return fmt.Errorf("harness %s: %w", os.Getenv("POSEIDON_HARNESS"), err)
	}
	ac := assembleConfigFromEnv()
	scrubStaleCredentials(ac)
	// The mounts cannot change during one boot, so packs, MCP and settings share a single module scan.
	loadModules = sync.OnceValues(scanMountedModules)
	defer func() { loadModules = scanMountedModules }()
	client := &http.Client{Timeout: 10 * time.Second}

	var (
		snap        *packs.Snapshot
		lay         layout
		assembleErr error
		background  sync.WaitGroup
	)
	assembled := make(chan struct{})
	go func() {
		defer close(assembled)
		snap, lay, assembleErr = assemblePacks(client, time.Sleep)
	}()
	// Secrets fail open: a session without them still runs, and a pane sourcing a missing file is a no-op.
	if _, err := refreshEnv(client); err != nil {
		slog.Warn("poseidon-init: secrets not written; the session starts without them", "error", err)
	}
	defer background.Wait()
	background.Go(func() {
		if err := syncMemory(memoryConfigFromEnv(), client); err != nil {
			slog.Warn("poseidon-init: memory not synced; the session starts with what the PVC holds", "error", err)
		}
	})
	background.Go(func() {
		if err := refreshLessons(client); err != nil {
			slog.Warn("poseidon-init: lessons not fetched; the session's first commands may show none", "error", err)
		}
	})
	<-assembled
	if assembleErr != nil {
		return fmt.Errorf("assemble: %w", assembleErr)
	}
	// After the packs, which lay out the workspace, and the secrets, which carry the VCS credentials.
	background.Go(func() { cloneRepos(filepath.Join(ac.dataDir, "workspace"), os.Getenv("POSEIDON_REPOS")) })
	// MCP reads the packs' status and the secrets' env (a server's requires).
	// A failed render-mcp leaves the session without auto-approve, not without a session.
	if _, err := mcpConfig(); err != nil && !errors.Is(err, errMCPRenderFailed) {
		return fmt.Errorf("mcp-config: %w", err)
	}
	background.Wait()
	return installAgentConfig(ac.dataDir, snap, lay, "boot")
}

// installAgentConfig writes the user's settings file for hooks and hands the agent config to the
// harness's render-settings at stage.
func installAgentConfig(dataDir string, snap *packs.Snapshot, lay layout, stage string) error {
	cfg := agentConfigFor(dataDir, snap, lay)
	if err := writeUserSettingsFile(dataDir, cfg.User); err != nil {
		return fmt.Errorf("user settings file: %w", err)
	}
	return renderAgentConfig(dataDir, cfg, stage)
}

// scrubStaleCredentials clears every installed harness's authFiles on the retained PVC when
// POSEIDON_OWNER_ID changes, before ttyd or agent panes start.
func scrubStaleCredentials(ac assembleConfig) {
	home, _ := os.UserHomeDir()
	owner := strings.TrimSpace(os.Getenv("POSEIDON_OWNER_ID"))
	if owner == "" || ac.dataDir == "" {
		return
	}
	globs := recordHarnessAuthGlobs(ac.dataDir)
	ownerFile := filepath.Join(ac.dataDir, ".poseidon-owner-id")
	prevBytes, err := os.ReadFile(ownerFile)
	prev := strings.TrimSpace(string(prevBytes))
	// Scrub harness auth files whenever the recorded owner is missing or differs from the
	// current owner so pre-upgrade PVCs cannot leak a prior owner's auth files on handoff.
	if err != nil || prev != owner {
		for _, p := range resolveHarnessAuthFiles(ac.dataDir, home, globs) {
			removeIfExists(p)
		}
	}
	if err := os.MkdirAll(ac.dataDir, 0o755); err == nil {
		_ = os.WriteFile(ownerFile, []byte(owner+"\n"), 0o600)
	}
}

func removeIfExists(path string) {
	if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
		slog.Warn("poseidon-init: failed to remove stale credential file", "path", path, "error", err)
	}
}

// assemblePacks fetches this vessel's snapshot and materialises it. A missing snapshot or
// org pack is retried with backoff so the agent never runs without its policy.
func assemblePacks(client *http.Client, sleep func(time.Duration)) (*packs.Snapshot, layout, error) {
	sc := snapshotConfigFromEnv()
	ac := assembleConfigFromEnv()
	for attempt := 0; ; attempt++ {
		s, err := fetchSnapshot(sc, client)
		var lay layout
		if err == nil {
			lay, err = assemble(ac, s, gatewayBundle(sc, bundleRoot(ac.dataDir), client))
		}
		if err == nil {
			return s, lay, nil
		}
		if !waitable(err) {
			return nil, layout{}, err
		}
		d := backoff(attempt)
		slog.Warn("poseidon-init: waiting for org policy; the agent will not start until it is in place",
			"error", err, "retryIn", d.String())
		_ = writeStatus(ac.dataDir, status{Waiting: err.Error()})
		sleep(d)
	}
}

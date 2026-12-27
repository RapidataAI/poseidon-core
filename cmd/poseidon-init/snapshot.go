package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/RapidataAI/poseidon-core/pkg/packs"
	"github.com/RapidataAI/poseidon-core/pkg/runspec"
)

// errSnapshotUnavailable means the gateway could not be asked and nothing is cached:
// the agent must wait, since which org rev it requires is unknown.
var errSnapshotUnavailable = errors.New("pack snapshot unavailable")

type snapshotConfig struct {
	gatewayURL string
	token      string
	vessel     string
	cachePath  string // last snapshot served, so a wake during a gateway outage still boots
}

func snapshotConfigFromEnv() snapshotConfig {
	return snapshotConfig{
		gatewayURL: os.Getenv("POSEIDON_GATEWAY_URL"),
		token:      os.Getenv("POSEIDON_AUTH_TOKEN"),
		vessel:     os.Getenv("POSEIDON_VESSEL_NAME"),
		cachePath:  filepath.Join(getenvDefault("DATA_DIR", runspec.DataDir), ".poseidon", "snapshot.json"),
	}
}

// fetchSnapshot returns this vessel's snapshot, nil without gateway wiring (a local compose boot),
// or the cached copy when the gateway is unreachable.
func fetchSnapshot(cfg snapshotConfig, client *http.Client) (*packs.Snapshot, error) {
	if cfg.gatewayURL == "" || cfg.token == "" || cfg.vessel == "" {
		return nil, nil
	}
	req, err := http.NewRequest(http.MethodGet, strings.TrimRight(cfg.gatewayURL, "/")+"/agent/snapshot", nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+cfg.token)
	req.Header.Set("X-Poseidon-Vessel", cfg.vessel)
	resp, err := client.Do(req)
	if err == nil {
		defer func() { _ = resp.Body.Close() }()
		switch resp.StatusCode {
		case http.StatusOK:
			b, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
			if err != nil {
				return cached(cfg.cachePath, err)
			}
			var s packs.Snapshot
			if err := json.Unmarshal(b, &s); err != nil {
				return nil, fmt.Errorf("decode snapshot: %w", err)
			}
			writeCache(cfg.cachePath, b)
			return &s, nil
		default:
			err = fmt.Errorf("GET /agent/snapshot: %s", resp.Status)
		}
	}
	return cached(cfg.cachePath, err)
}

// writeCache records the last snapshot served.
func writeCache(path string, b []byte) {
	_ = os.MkdirAll(filepath.Dir(path), 0o755)
	_ = os.WriteFile(path, b, 0o644)
}

func cached(path string, cause error) (*packs.Snapshot, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", errSnapshotUnavailable, cause)
	}
	var s *packs.Snapshot
	if err := json.Unmarshal(b, &s); err != nil || s == nil {
		return nil, fmt.Errorf("%w: cached snapshot unreadable: %v", errSnapshotUnavailable, err)
	}
	return s, nil
}

// waitable reports whether a boot failure clears on its own once the gateway is back.
func waitable(err error) bool {
	return errors.Is(err, errSnapshotUnavailable) || errors.Is(err, ErrPolicyUnavailable)
}

// backoff is 1s, 2s, 4s … capped at 30s.
func backoff(attempt int) time.Duration {
	d := time.Second << min(attempt, 5)
	return min(d, 30*time.Second)
}

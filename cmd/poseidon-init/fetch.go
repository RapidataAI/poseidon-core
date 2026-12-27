package main

import (
	"encoding/hex"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	"github.com/RapidataAI/poseidon-core/pkg/packs"
)

// bundleFetcher returns the directory holding the bundle whose tree hash is sha.
type bundleFetcher func(sha string) (string, error)

// bundleRoot holds each bundle sealed under its tree hash, so a wake during a gateway outage boots
// from the cached snapshot's bundle.
func bundleRoot(dataDir string) string { return filepath.Join(dataDir, ".poseidon", "bundles") }

// gatewayBundle reads the bundle from the PVC, else from GET /agent/packs, checking its tree hash every time.
func gatewayBundle(sc snapshotConfig, root string, client *http.Client) bundleFetcher {
	return func(sha string) (string, error) {
		if b, err := hex.DecodeString(sha); err != nil || len(b) != 32 {
			return "", fmt.Errorf("bundle hash %q is not a sha256", sha)
		}
		dir := filepath.Join(root, sha)
		if t, err := packs.ReadTree(dir, packs.MaxBundleBytes); err == nil && len(t) > 0 && t.Hash() == sha {
			return dir, nil
		}
		if sc.gatewayURL == "" || sc.token == "" || sc.vessel == "" {
			return "", fmt.Errorf("bundle %s is not cached and there is no gateway to fetch it from", sha)
		}
		url := strings.TrimRight(sc.gatewayURL, "/") + "/agent/packs"
		req, err := http.NewRequest(http.MethodGet, url, nil)
		if err != nil {
			return "", err
		}
		req.Header.Set("Authorization", "Bearer "+sc.token)
		req.Header.Set("X-Poseidon-Vessel", sc.vessel)
		resp, err := client.Do(req)
		if err != nil {
			return "", err
		}
		defer func() { _ = resp.Body.Close() }()
		if resp.StatusCode != http.StatusOK {
			return "", fmt.Errorf("GET %s: %s", url, resp.Status)
		}
		t, err := packs.Unarchive(resp.Body, packs.MaxBundleBytes)
		if err != nil {
			return "", fmt.Errorf("bundle: %w", err)
		}
		if got := t.Hash(); got != sha {
			return "", fmt.Errorf("bundle sha256 %s, snapshot pins %s", got, sha)
		}
		tmp := dir + ".partial"
		_ = packs.RemoveTree(tmp)
		if err := packs.WriteTree(tmp, t); err != nil {
			return "", err
		}
		_ = packs.RemoveTree(dir)
		if err := os.Rename(tmp, dir); err != nil {
			return "", err
		}
		return dir, nil
	}
}

// pruneBundles drops every cached bundle but keep.
func pruneBundles(dataDir, keep string) {
	root := bundleRoot(dataDir)
	entries, _ := os.ReadDir(root)
	for _, e := range entries {
		if e.Name() != keep {
			_ = packs.RemoveTree(filepath.Join(root, e.Name()))
		}
	}
}

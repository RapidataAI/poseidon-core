package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/RapidataAI/poseidon-core/pkg/runspec"
	"github.com/RapidataAI/poseidon-core/pkg/usermemory"
)

type memoryConfig struct {
	snapshot  snapshotConfig
	dir       string // the agent's memory directory, shared by every project (agent config memoryDir)
	statePath string // what was last in sync with the gateway, and for whom
	disabled  bool
	wait      bool // queue behind a sync already running instead of skipping
}

func memoryConfigFromEnv() memoryConfig {
	data := getenvDefault("DATA_DIR", runspec.DataDir)
	return memoryConfig{
		snapshot:  snapshotConfigFromEnv(),
		dir:       filepath.Join(data, ".poseidon", "memory"),
		statePath: filepath.Join(data, ".poseidon", "memory-sync.json"),
		disabled:  os.Getenv("POSEIDON_DISABLE_USER_MEMORY") == "1",
	}
}

// memoryState is the base of the three-way merge: path → sha256 and text at the last sync.
type memoryState struct {
	Owner string            `json:"owner"`
	Base  map[string]string `json:"base"`
	Text  map[string]string `json:"text,omitempty"`
}

// memoryPost is POST /agent/memory; Base makes the gateway refuse it once a path it touches moved.
type memoryPost struct {
	Base int64 `json:"base"`
	usermemory.Change
}

// syncMemory merges the local memory directory with the owner's copy on the gateway. A path
// changed locally since the last sync is pushed, merged by line when the gateway's changed too;
// any other path takes the gateway's version.
func syncMemory(cfg memoryConfig, client *http.Client) error {
	sc := cfg.snapshot
	if cfg.disabled || sc.gatewayURL == "" || sc.token == "" || sc.vessel == "" {
		return nil
	}
	if err := os.MkdirAll(cfg.dir, 0o755); err != nil {
		return err
	}
	unlock, ok := lockFile(cfg.statePath+".lock", cfg.wait)
	if !ok {
		return nil
	}
	defer unlock()
	for attempt := 0; ; attempt++ {
		err := syncMemoryOnce(cfg, client)
		if !errors.Is(err, errMemoryMoved) || attempt == 3 {
			return err
		}
	}
}

func syncMemoryOnce(cfg memoryConfig, client *http.Client) error {
	sc := cfg.snapshot
	remote, err := memoryRequest(sc, client, http.MethodGet, nil)
	if errors.Is(err, errMemoryOff) {
		return nil
	}
	if errors.Is(err, errMemoryShared) {
		return wipeCachedMemory(cfg)
	}
	if err != nil {
		return err
	}
	st := readMemoryState(cfg.statePath)
	// A fork clones the PVC of a session someone else may own.
	if st.Owner != "" && st.Owner != remote.Owner {
		if err := clearDir(cfg.dir); err != nil {
			return err
		}
		st = memoryState{}
	}
	local, skipped, err := readMemoryDir(cfg.dir)
	if err != nil {
		return err
	}
	change, pushed := diffMemory(st, local, skipped, filesByPath(remote.Files))
	final := filesByPath(remote.Files)
	if len(change.Put)+len(change.Delete) > 0 {
		after, err := memoryRequest(sc, client, http.MethodPost, &memoryPost{Base: remote.Rev, Change: change})
		switch {
		case errors.Is(err, errMemoryShared):
			fmt.Fprintln(os.Stderr, "poseidon-init: memory edits dropped: this vessel is shared with another person, "+
				"so it may not change its owner's memory")
			return wipeCachedMemory(cfg)
		case err != nil:
			return err
		default:
			final = filesByPath(after.Files)
		}
	}
	base, text, err := applyMemory(cfg.dir, local, skipped, final, pushed)
	if err != nil {
		return err
	}
	return writeMemoryState(cfg.statePath, memoryState{Owner: remote.Owner, Base: base, Text: text})
}

func wipeCachedMemory(cfg memoryConfig) error {
	if err := clearDir(cfg.dir); err != nil {
		return err
	}
	if err := os.Remove(cfg.statePath); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}

// diffMemory returns what changed locally since the last sync, and every path it covers. A local
// delete of a file the gateway changed since is dropped, so the gateway's version comes back.
func diffMemory(st memoryState, local map[string]string, skipped map[string]bool,
	remote map[string]string) (usermemory.Change, map[string]bool) {
	var change usermemory.Change
	pushed := map[string]bool{}
	for p, body := range local {
		h, inBase := st.Base[p]
		if h == usermemory.Hash(body) {
			continue
		}
		pushed[p] = true
		r, ok := remote[p]
		if ok && r == body {
			continue
		}
		if ok && (!inBase || usermemory.Hash(r) != h) {
			var base *string
			if t, has := st.Text[p]; has && inBase && usermemory.Hash(t) == h {
				base = &t
			}
			if merged, ok := mergeLines(base, body, r); ok {
				body = merged
			} else {
				slog.Warn("poseidon-init: memory file too long to merge, keeping the local version", "path", p)
			}
		}
		change.Put = append(change.Put, usermemory.File{Path: p, Body: body})
	}
	for p, h := range st.Base {
		if _, ok := local[p]; !ok && !skipped[p] {
			r, inRemote := remote[p]
			if inRemote && usermemory.Hash(r) != h {
				continue
			}
			pushed[p] = true
			if inRemote {
				change.Delete = append(change.Delete, p)
			}
		}
	}
	return change, pushed
}

// applyMemory brings every path to the gateway's version and returns the new base, as hashes and text.
func applyMemory(dir string, local map[string]string, skipped map[string]bool, final map[string]string,
	pushed map[string]bool) (map[string]string, map[string]string, error) {
	base, text := map[string]string{}, map[string]string{}
	for p, body := range final {
		base[p], text[p] = usermemory.Hash(body), body
		if b, ok := local[p]; (!ok || b != body) && !skipped[p] {
			if err := writeFileAtomic(filepath.Join(dir, filepath.FromSlash(p)), body); err != nil {
				return nil, nil, err
			}
		}
	}
	for p, body := range local {
		if _, ok := final[p]; ok {
			continue
		}
		if pushed[p] {
			base[p] = usermemory.Hash(body)
			continue
		}
		err := os.Remove(filepath.Join(dir, filepath.FromSlash(p)))
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return nil, nil, err
		}
	}
	return base, text, nil
}

var (
	// errMemoryOff is the gateway answering 404: this deployment runs no memory module.
	errMemoryOff = errors.New("this deployment keeps no personal memory")
	// errMemoryMoved is the gateway answering 409: another vessel synced a path this one pushes.
	errMemoryMoved = errors.New("memory moved since this sync read it")
	// errMemoryShared is the gateway refusing a push from a vessel someone besides its owner can drive.
	errMemoryShared = errors.New("this vessel may not change its owner's memory")
)

func memoryRequest(sc snapshotConfig, client *http.Client, method string,
	c *memoryPost) (*usermemory.State, error) {
	var body io.Reader
	if c != nil {
		b, err := json.Marshal(c)
		if err != nil {
			return nil, err
		}
		body = bytes.NewReader(b)
	}
	url := strings.TrimRight(sc.gatewayURL, "/") + "/agent/memory"
	req, err := http.NewRequest(method, url, body)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+sc.token)
	req.Header.Set("X-Poseidon-Vessel", sc.vessel)
	req.Header.Set("Content-Type", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	b, err := io.ReadAll(io.LimitReader(resp.Body, 4*usermemory.MaxTotalBytes))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode == http.StatusNotFound {
		return nil, errMemoryOff
	}
	if resp.StatusCode == http.StatusConflict {
		return nil, errMemoryMoved
	}
	if resp.StatusCode == http.StatusForbidden && bytes.Contains(b, []byte("shared_vessel")) {
		return nil, errMemoryShared
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("%s %s: %s: %s", method, url, resp.Status, strings.TrimSpace(string(b)))
	}
	var s usermemory.State
	if err := json.Unmarshal(b, &s); err != nil {
		return nil, fmt.Errorf("decode memory: %w", err)
	}
	if s.Owner == "" {
		return nil, errors.New("gateway returned memory without an owner")
	}
	return &s, nil
}

// readMemoryDir returns the files the gateway would accept, and the syncable paths too large
// to send, which the merge must neither push nor overwrite.
func readMemoryDir(dir string) (map[string]string, map[string]bool, error) {
	out, skipped := map[string]string{}, map[string]bool{}
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !d.Type().IsRegular() {
			return err
		}
		rel, err := filepath.Rel(dir, path)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		if !usermemory.ValidPath(rel) {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		if info.Size() > usermemory.MaxFileBytes {
			slog.Warn("poseidon-init: memory file too large to sync", "path", rel, "bytes", info.Size())
			skipped[rel] = true
			return nil
		}
		b, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		out[rel] = string(b)
		return nil
	})
	return out, skipped, err
}

func clearDir(dir string) error {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	for _, e := range entries {
		if err := os.RemoveAll(filepath.Join(dir, e.Name())); err != nil {
			return err
		}
	}
	return nil
}

func readMemoryState(path string) memoryState {
	var st memoryState
	if b, err := os.ReadFile(path); err == nil {
		_ = json.Unmarshal(b, &st)
	}
	if st.Base == nil {
		st.Base = map[string]string{}
	}
	return st
}

func writeMemoryState(path string, st memoryState) error {
	b, err := json.Marshal(st)
	if err != nil {
		return err
	}
	return writeFileAtomic(path, string(b))
}

func writeFileAtomic(path, body string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	// A temp name of its own: two writers of one path must not interleave in one file.
	f, err := os.CreateTemp(filepath.Dir(path), filepath.Base(path)+".*.partial")
	if err != nil {
		return err
	}
	_, err = f.WriteString(body)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Chmod(f.Name(), 0o644)
	}
	if err == nil {
		err = os.Rename(f.Name(), path)
	}
	if err != nil {
		_ = os.Remove(f.Name())
	}
	return err
}

// lockFile takes an exclusive lock; without wait, a sync already running makes this one a no-op.
func lockFile(path string, wait bool) (func(), bool) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		return nil, false
	}
	how := syscall.LOCK_EX
	if !wait {
		how |= syscall.LOCK_NB
	}
	if err := syscall.Flock(int(f.Fd()), how); err != nil {
		_ = f.Close()
		return nil, false
	}
	return func() { _ = f.Close() }, true
}

func filesByPath(files []usermemory.File) map[string]string {
	out := make(map[string]string, len(files))
	for _, f := range files {
		out[f.Path] = f.Body
	}
	return out
}

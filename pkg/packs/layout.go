package packs

import (
	"bufio"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// managedList names the rule files SyncRules wrote into a rules dir, so it can prune them.
const managedList = ".poseidon-managed"

// LinkSkills makes dest a farm of symlinks into the pack skill dirs. An unchanged farm is left alone.
func LinkSkills(skills []Installed, dest string) error {
	var sb strings.Builder
	for _, s := range skills {
		sb.WriteString(s.Name + "\x00" + s.Dir + "\n")
	}
	sum := sha256.Sum256([]byte(sb.String()))
	sig := "packs:" + hex.EncodeToString(sum[:])
	stamp := filepath.Join(dest, ".poseidon-skills-sig")
	if cur, err := os.ReadFile(stamp); err == nil && string(cur) == sig {
		return nil
	}
	if err := os.RemoveAll(dest); err != nil {
		return err
	}
	if err := os.MkdirAll(dest, 0o755); err != nil {
		return err
	}
	for _, s := range skills {
		if err := os.Symlink(s.Dir, filepath.Join(dest, s.Name)); err != nil {
			return err
		}
	}
	return os.WriteFile(stamp, []byte(sig), 0o644)
}

// SyncRules writes each body (keyed by file name) as a read-only copy and removes the ones a previous
// call wrote that are no longer given. Rule files it did not write are left alone.
func SyncRules(dir string, rules map[string]string) error {
	prev := readLines(filepath.Join(dir, managedList))
	if len(rules) == 0 && len(prev) == 0 {
		return nil
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	names := make([]string, 0, len(rules))
	for name, body := range rules {
		names = append(names, name)
		dst := filepath.Join(dir, name)
		if b, err := os.ReadFile(dst); err == nil && string(b) == body {
			continue
		}
		_ = os.Remove(dst)
		if err := os.WriteFile(dst, []byte(body), 0o444); err != nil {
			return err
		}
	}
	slices.Sort(names)
	for _, old := range prev {
		if _, keep := rules[old]; !keep && filepath.Base(old) == old {
			_ = os.Remove(filepath.Join(dir, old))
		}
	}
	return os.WriteFile(filepath.Join(dir, managedList), []byte(strings.Join(names, "\n")+"\n"), 0o644)
}

func readLines(path string) []string {
	f, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer func() { _ = f.Close() }()
	var out []string
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		if t := strings.TrimSpace(sc.Text()); t != "" {
			out = append(out, t)
		}
	}
	return out
}

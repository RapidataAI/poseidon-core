package packs

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"sort"
	"strings"
)

// MaxPackBytes caps one pack revision's total file size.
const MaxPackBytes = 8 << 20

// Tree is a pack revision's files, keyed by slash path relative to the pack root.
type Tree map[string][]byte

// Hash is the revision's sha256: over sorted "path\0sha256(content)\n" lines, so it
// verifies the extracted files whatever the archive bytes look like.
func (t Tree) Hash() string {
	paths := make([]string, 0, len(t))
	for p := range t {
		paths = append(paths, p)
	}
	sort.Strings(paths)
	h := sha256.New()
	for _, p := range paths {
		sum := sha256.Sum256(t[p])
		fmt.Fprintf(h, "%s\x00%s\n", p, hex.EncodeToString(sum[:]))
	}
	return hex.EncodeToString(h.Sum(nil))
}

// ValidPath reports whether p is a clean relative path inside a pack.
func ValidPath(p string) bool {
	return p != "" && !strings.HasPrefix(p, "/") && path.Clean(p) == p &&
		p != "." && p != ".." && !strings.HasPrefix(p, "../")
}

// ReadTree reads every regular file under dir, refusing more than limit bytes.
func ReadTree(dir string, limit int) (Tree, error) {
	t := Tree{}
	total := 0
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		if !d.Type().IsRegular() {
			return nil
		}
		rel, err := filepath.Rel(dir, p)
		if err != nil {
			return err
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		if total += len(b); total > limit {
			return fmt.Errorf("tree over %d bytes", limit)
		}
		t[filepath.ToSlash(rel)] = b
		return nil
	})
	return t, err
}

// WriteTree writes t into dir, which must not exist yet, and leaves it read-only:
// remove it with RemoveTree.
func WriteTree(dir string, t Tree) error {
	for p, b := range t {
		if !ValidPath(p) {
			return fmt.Errorf("invalid pack path %q", p)
		}
		full := filepath.Join(dir, filepath.FromSlash(p))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(full, b, FileMode(b)); err != nil {
			return err
		}
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	return chmodDirs(dir, 0o555)
}

// FileMode is the read-only mode a tree file is written with: executable when it starts
// with "#!", since a revision stores no modes and skills run their scripts directly.
func FileMode(b []byte) os.FileMode {
	if bytes.HasPrefix(b, []byte("#!")) {
		return 0o555
	}
	return 0o444
}

// RemoveTree deletes a tree WriteTree sealed; a missing dir is not an error.
func RemoveTree(dir string) error {
	if _, err := os.Lstat(dir); errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err := chmodDirs(dir, 0o755); err != nil {
		return err
	}
	return os.RemoveAll(dir)
}

func chmodDirs(dir string, mode os.FileMode) error {
	var dirs []string
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err == nil && d.IsDir() {
			dirs = append(dirs, p)
		}
		return err
	})
	if err != nil {
		return err
	}
	if mode&0o200 != 0 {
		for _, d := range dirs {
			if err := os.Chmod(d, mode); err != nil {
				return err
			}
		}
		return nil
	}
	for _, d := range slices.Backward(dirs) {
		if err := os.Chmod(d, mode); err != nil {
			return err
		}
	}
	return nil
}

// Archive is t as a gzip-compressed tar, entries sorted, zeroed times.
func (t Tree) Archive() ([]byte, error) {
	paths := make([]string, 0, len(t))
	for p := range t {
		paths = append(paths, p)
	}
	sort.Strings(paths)
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for _, p := range paths {
		hdr := &tar.Header{Name: p, Mode: 0o644, Size: int64(len(t[p])), Typeflag: tar.TypeReg}
		if err := tw.WriteHeader(hdr); err != nil {
			return nil, err
		}
		if _, err := tw.Write(t[p]); err != nil {
			return nil, err
		}
	}
	if err := tw.Close(); err != nil {
		return nil, err
	}
	if err := gz.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// Unarchive reads a gzip tar of regular files, refusing paths that escape the root and more than limit bytes.
func Unarchive(r io.Reader, limit int) (Tree, error) {
	gz, err := gzip.NewReader(io.LimitReader(r, int64(limit)))
	if err != nil {
		return nil, err
	}
	tr := tar.NewReader(gz)
	t := Tree{}
	total := 0
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return t, nil
		}
		if err != nil {
			return nil, err
		}
		if h.Typeflag != tar.TypeReg || !ValidPath(h.Name) {
			return nil, fmt.Errorf("refusing tar entry %q", h.Name)
		}
		b, err := io.ReadAll(io.LimitReader(tr, int64(limit)+1))
		if err != nil {
			return nil, err
		}
		if total += len(b); total > limit {
			return nil, fmt.Errorf("tree over %d bytes", limit)
		}
		t[h.Name] = b
	}
}

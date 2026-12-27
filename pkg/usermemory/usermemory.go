// Package usermemory is the wire contract between poseidon-init and the gateway for
// a person's agent auto-memory: the file set, its limits and which paths count.
package usermemory

import (
	"crypto/sha256"
	"encoding/hex"
	"strings"

	"github.com/RapidataAI/poseidon-core/pkg/packs"
)

const (
	MaxFileBytes  = 64 << 10
	MaxTotalBytes = 1 << 20
	MaxFiles      = 500
)

// File is one memory file, Path relative to the memory directory with forward slashes.
type File struct {
	Path string `json:"path"`
	Body string `json:"body"`
}

// State is GET /agent/memory: the owner the files belong to, the files, and the
// store revision they are (0 before the first write).
type State struct {
	Owner string `json:"owner"`
	Rev   int64  `json:"rev"`
	Files []File `json:"files"`
}

// Change is POST /agent/memory, applied as one revision.
type Change struct {
	Put    []File   `json:"put,omitempty"`
	Delete []string `json:"delete,omitempty"`
}

// ValidPath is a pack path that is also markdown and has no dot segments, so the
// harness's own state and a sync's .partial files never travel.
func ValidPath(p string) bool {
	if len(p) > 255 || !packs.ValidPath(p) || strings.ContainsAny(p, "\\\x00") || !strings.HasSuffix(p, ".md") {
		return false
	}
	for seg := range strings.SplitSeq(p, "/") {
		if strings.HasPrefix(seg, ".") || seg == "" {
			return false
		}
	}
	return true
}

// Hash is how both sides compare a body without shipping it.
func Hash(body string) string {
	sum := sha256.Sum256([]byte(body))
	return hex.EncodeToString(sum[:])
}

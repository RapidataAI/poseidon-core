package moduletest

import (
	"context"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
	"github.com/RapidataAI/poseidon-core/pkg/usermemory"
)

// WithMemory replaces the default *Memories, which starts empty.
func WithMemory(m moduleapi.MemoryPoint) Option { return func(h *Host) { h.platform.memory = m } }

// Memory implements moduleapi.Host.
func (h *Host) Memory() moduleapi.MemoryPoint {
	h.useSeam(moduleapi.SeamMemory)
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.platform.memory == nil {
		h.platform.memory = &Memories{}
	}
	return h.platform.memory
}

// Memories is an in-memory moduleapi.MemoryPoint: every revision of each owner's files, with the
// gateway's rule that a Rewrite may not touch a path changed after its Base.
type Memories struct {
	mu   sync.Mutex
	revs map[string][]MemoryRevision
}

// MemoryRevision is one write: the files after it, and the Rewrite's vessel ("" by hand) and label.
type MemoryRevision struct {
	Files  map[string]string
	Vessel string
	Label  string
	At     time.Time
}

// Sync writes files as owner's next revision, as a vessel's memory sync does.
func (m *Memories) Sync(owner string, files map[string]string) int64 {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.add(owner, MemoryRevision{Files: maps.Clone(files), At: time.Now()})
}

// Revisions is owner's revisions, oldest first; revision n is at index n-1.
func (m *Memories) Revisions(owner string) []MemoryRevision {
	m.mu.Lock()
	defer m.mu.Unlock()
	return slices.Clone(m.revs[owner])
}

func (m *Memories) add(owner string, r MemoryRevision) int64 {
	if m.revs == nil {
		m.revs = map[string][]MemoryRevision{}
	}
	m.revs[owner] = append(m.revs[owner], r)
	return int64(len(m.revs[owner]))
}

func (m *Memories) files(owner string, rev int64) map[string]string {
	if rev <= 0 {
		return map[string]string{}
	}
	return m.revs[owner][rev-1].Files
}

// Pack implements moduleapi.MemoryPoint: "memory/" and the users.id.
func (m *Memories) Pack(owner string) string {
	if strings.TrimSpace(owner) == "" {
		return ""
	}
	return "memory/" + owner
}

// Owners implements moduleapi.MemoryPoint.
func (m *Memories) Owners(context.Context) ([]moduleapi.MemoryOwner, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]moduleapi.MemoryOwner, 0, len(m.revs))
	for _, owner := range slices.Sorted(maps.Keys(m.revs)) {
		revs := m.revs[owner]
		out = append(out, moduleapi.MemoryOwner{UserID: owner, Rev: int64(len(revs)), At: revs[len(revs)-1].At})
	}
	return out, nil
}

// Read implements moduleapi.MemoryPoint.
func (m *Memories) Read(_ context.Context, owner string) (int64, []usermemory.File, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	rev := int64(len(m.revs[owner]))
	return rev, sortedFiles(m.files(owner, rev)), nil
}

// ReadAt implements moduleapi.MemoryPoint.
func (m *Memories) ReadAt(_ context.Context, owner string, rev int64) ([]usermemory.File, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if rev <= 0 || rev > int64(len(m.revs[owner])) {
		return nil, moduleapi.ErrMemoryNoRevision
	}
	return sortedFiles(m.files(owner, rev)), nil
}

// Rewrite implements moduleapi.MemoryPoint.
func (m *Memories) Rewrite(_ context.Context, owner string, w moduleapi.MemoryWrite) (int64, []usermemory.File, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	latest := int64(len(m.revs[owner]))
	now := m.files(owner, latest)
	for _, p := range slices.Concat(w.Change.Delete, pathsOf(w.Change.Put)) {
		if !usermemory.ValidPath(p) {
			return 0, nil, moduleapi.ErrMemoryRefused
		}
	}
	if !w.Unguarded {
		if w.Base < 0 || w.Base > latest {
			return 0, nil, moduleapi.ErrMemoryMoved
		}
		base := m.files(owner, w.Base)
		for _, p := range slices.Concat(w.Change.Delete, pathsOf(w.Change.Put)) {
			b, inBase := base[p]
			n, inNow := now[p]
			if inBase != inNow || b != n {
				return 0, nil, moduleapi.ErrMemoryMoved
			}
		}
	}
	next := maps.Clone(now)
	for _, p := range w.Change.Delete {
		delete(next, p)
	}
	for _, f := range w.Change.Put {
		next[f.Path] = f.Body
	}
	if maps.Equal(next, now) {
		return latest, sortedFiles(now), nil
	}
	rev := m.add(owner, MemoryRevision{Files: next, Vessel: w.Vessel, Label: w.Label, At: time.Now()})
	return rev, sortedFiles(next), nil
}

func sortedFiles(files map[string]string) []usermemory.File {
	out := make([]usermemory.File, 0, len(files))
	for _, p := range slices.Sorted(maps.Keys(files)) {
		out = append(out, usermemory.File{Path: p, Body: files[p]})
	}
	return out
}

func pathsOf(files []usermemory.File) []string {
	out := make([]string, 0, len(files))
	for _, f := range files {
		out = append(out, f.Path)
	}
	return out
}

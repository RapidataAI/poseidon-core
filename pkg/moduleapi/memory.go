package moduleapi

import (
	"context"
	"errors"
	"time"

	"github.com/RapidataAI/poseidon-core/pkg/usermemory"
)

// MemoryPoint is each person's agent auto-memory: one revisioned set of Markdown files that
// their vessels sync and Settings › You edits and reverts.
type MemoryPoint interface {
	// Pack names the pack owner's (a users.id) history lives under (/api/packs/{pack}/revisions).
	Pack(owner string) string
	// Owners is everyone with memory, each with its newest revision.
	Owners(ctx context.Context) ([]MemoryOwner, error)
	// Read is owner's memory at its newest revision, 0 before the first write.
	Read(ctx context.Context, owner string) (rev int64, files []usermemory.File, err error)
	// ReadAt is owner's memory at revision rev; ErrMemoryNoRevision when there is none.
	ReadAt(ctx context.Context, owner string, rev int64) ([]usermemory.File, error)
	// Rewrite applies w.Change as one revision and returns it, or the newest when nothing changed.
	Rewrite(ctx context.Context, owner string, w MemoryWrite) (int64, []usermemory.File, error)
}

// MemoryOwner is one person's memory: its newest revision and when it was written.
type MemoryOwner struct {
	UserID string
	Rev    int64
	At     time.Time
}

// MemoryWrite is a change made from revision Base by Vessel ("" for the owner by hand); Label opens
// the revision's message. Unguarded applies it onto the newest revision whatever changed after Base.
type MemoryWrite struct {
	Base      int64
	Unguarded bool
	Vessel    string
	Label     string
	Change    usermemory.Change
}

var (
	// ErrMemoryMoved is a Rewrite touching a path that changed after its Base.
	ErrMemoryMoved = errors.New("memory changed since that revision")
	// ErrMemoryRefused is a Rewrite with a path that is not memory.
	ErrMemoryRefused = errors.New("memory refused the change")
	// ErrMemoryTooLarge is a Rewrite past memory's size or file-count limits.
	ErrMemoryTooLarge = errors.New("memory exceeds its size or file-count limit")
	// ErrMemoryNoRevision is a ReadAt of a revision that does not exist.
	ErrMemoryNoRevision = errors.New("no such memory revision")
)

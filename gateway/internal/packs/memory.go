package packs

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"math/rand/v2"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/RapidataAI/poseidon-core/gateway/internal/db/sqlc"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
	"github.com/RapidataAI/poseidon-core/pkg/packs"
	"github.com/RapidataAI/poseidon-core/pkg/usermemory"
)

var (
	ErrInvalidMemoryPath = errors.New("memory paths must be relative .md paths without dot segments")
	ErrMemoryTooLarge    = errors.New("memory exceeds its size or file-count limit")
)

// MemoryPack is the pack holding userID's agent memory, "memory/<users.id>"; "" for anything that is
// not a user id. Only its owner reads it, and no vessel assembles it as a pack.
func MemoryPack(userID string) string {
	if id := personID(userID); id != "" {
		return "memory/" + id
	}
	return ""
}

// Memory returns the owner's memory files at their newest revision.
func (s *Store) Memory(ctx context.Context, owner string) (int64, []usermemory.File, error) {
	pack := MemoryPack(owner)
	if pack == "" {
		return 0, nil, ErrInvalidPack
	}
	tx, err := s.db.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return 0, nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	q := s.q.WithTx(tx)
	rev, err := latestLive(ctx, q, pack)
	if err != nil || rev == 0 {
		return 0, []usermemory.File{}, err
	}
	t, err := revisionTree(ctx, q, pack, rev)
	return rev, memoryFiles(t), err
}

// memoryWrite is how a change lands: label opens the revision's message, and a guarded write
// refuses to touch a path that changed after revision base (moduleapi.ErrMemoryMoved).
type memoryWrite struct {
	label   string
	guarded bool
	base    int64
}

// writeMemory writes c onto the owner's newest memory as one revision by a, and returns the
// result. A change that leaves the files as they were writes no revision.
func (s *Store) writeMemory(ctx context.Context, owner string, a Author, c usermemory.Change,
	w memoryWrite) (int64, []usermemory.File, error) {
	pack := MemoryPack(owner)
	if pack == "" {
		return 0, nil, ErrInvalidPack
	}
	for _, f := range c.Put {
		if !usermemory.ValidPath(f.Path) {
			return 0, nil, ErrInvalidMemoryPath
		}
		if len(f.Body) > usermemory.MaxFileBytes {
			return 0, nil, ErrMemoryTooLarge
		}
	}
	for _, p := range c.Delete {
		if !usermemory.ValidPath(p) {
			return 0, nil, ErrInvalidMemoryPath
		}
	}
	// Two vessels of one owner syncing at once is normal; serializable makes one of them retry.
	for attempt := 0; ; attempt++ {
		rev, t, err := s.applyMemory(ctx, pack, a, c, w)
		var pgErr *pgconn.PgError
		if attempt < 8 && errors.As(err, &pgErr) &&
			(pgErr.Code == pgerrcode.SerializationFailure || pgErr.Code == pgerrcode.UniqueViolation) {
			select {
			case <-ctx.Done():
				return 0, nil, ctx.Err()
			case <-time.After(time.Duration(attempt+1) * time.Duration(10+rand.IntN(40)) * time.Millisecond):
			}
			continue
		}
		if err != nil {
			return 0, nil, err
		}
		return rev, memoryFiles(t), nil
	}
}

func (s *Store) applyMemory(ctx context.Context, pack string, a Author,
	c usermemory.Change, w memoryWrite) (int64, packs.Tree, error) {
	tx, err := s.db.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.Serializable})
	if err != nil {
		return 0, nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	q := s.q.WithTx(tx)

	latest, err := latestLive(ctx, q, pack)
	if err != nil {
		return 0, nil, err
	}
	tree := packs.Tree{}
	if latest > 0 {
		if tree, err = revisionTree(ctx, q, pack, latest); err != nil {
			return 0, nil, err
		}
	}
	if w.guarded {
		if err := unmoved(ctx, q, pack, w.base, latest, tree, c); err != nil {
			return 0, nil, err
		}
	}
	next := maps.Clone(tree)
	for _, p := range c.Delete {
		delete(next, p)
	}
	for _, f := range c.Put {
		next[f.Path] = []byte(f.Body)
	}
	total := 0
	for _, b := range next {
		total += len(b)
	}
	if len(next) > usermemory.MaxFiles || total > usermemory.MaxTotalBytes {
		return 0, nil, ErrMemoryTooLarge
	}
	if next.Hash() == tree.Hash() {
		return latest, tree, nil
	}

	author, err := authorUUID(a)
	if err != nil {
		return 0, nil, err
	}
	rev, err := q.NextRev(ctx, pack)
	if err != nil {
		return 0, nil, err
	}
	var parent *int64
	var vesselRef *string
	if latest > 0 {
		parent = &latest
	}
	if a.Vessel != "" {
		vesselRef = &a.Vessel
	}
	if _, err := q.InsertRevision(ctx, sqlc.InsertRevisionParams{
		Pack: pack, Rev: rev, ParentRev: parent, State: StateLive, AuthorID: author,
		AuthorKind: a.Kind, Vessel: vesselRef, Message: memoryMessage(w.label, tree, next), Sha256: next.Hash(),
	}); err != nil {
		return 0, nil, err
	}
	if err := insertTree(ctx, q, pack, rev, next); err != nil {
		return 0, nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, nil, err
	}
	return rev, next, nil
}

// unmoved refuses c when a path it touches differs between revision base and latest, whose tree is now.
func unmoved(ctx context.Context, q *sqlc.Queries, pack string, base, latest int64, now packs.Tree,
	c usermemory.Change) error {
	if base == latest {
		return nil
	}
	if base < 0 || base > latest {
		return moduleapi.ErrMemoryMoved
	}
	then := packs.Tree{}
	if base > 0 {
		var err error
		if then, err = revisionTree(ctx, q, pack, base); err != nil {
			return err
		}
	}
	touched := slices.Clone(c.Delete)
	for _, f := range c.Put {
		touched = append(touched, f.Path)
	}
	for _, p := range touched {
		b, inThen := then[p]
		n, inNow := now[p]
		if inThen != inNow || string(b) != string(n) {
			return moduleapi.ErrMemoryMoved
		}
	}
	return nil
}

// memoryMessage names what a write changed, which is all a revision of memory has to say.
func memoryMessage(label string, before, after packs.Tree) string {
	var parts []string
	for _, p := range sortedPaths(after) {
		if b, ok := before[p]; !ok {
			parts = append(parts, "+"+p)
		} else if string(b) != string(after[p]) {
			parts = append(parts, "~"+p)
		}
	}
	for _, p := range sortedPaths(before) {
		if _, ok := after[p]; !ok {
			parts = append(parts, "-"+p)
		}
	}
	if len(parts) > 20 {
		return fmt.Sprintf("%s: %s … (%d files)", label, strings.Join(parts[:20], " "), len(parts))
	}
	return label + ": " + strings.Join(parts, " ")
}

func sortedPaths(t packs.Tree) []string {
	out := make([]string, 0, len(t))
	for p := range t {
		out = append(out, p)
	}
	sort.Strings(out)
	return out
}

func memoryFiles(t packs.Tree) []usermemory.File {
	out := make([]usermemory.File, 0, len(t))
	for _, p := range sortedPaths(t) {
		out = append(out, usermemory.File{Path: p, Body: string(t[p])})
	}
	return out
}

// MemoryPoint is the Store as modules reach people's memory (moduleapi.MemoryPoint).
type MemoryPoint struct{ Store *Store }

// Pack implements moduleapi.MemoryPoint.
func (MemoryPoint) Pack(owner string) string { return MemoryPack(owner) }

// Owners implements moduleapi.MemoryPoint.
func (m MemoryPoint) Owners(ctx context.Context) ([]moduleapi.MemoryOwner, error) {
	rows, err := m.Store.q.LatestMemoryRevisions(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]moduleapi.MemoryOwner, 0, len(rows))
	for _, r := range rows {
		if id := strings.TrimPrefix(r.Pack, "memory/"); MemoryPack(id) == r.Pack {
			out = append(out, moduleapi.MemoryOwner{UserID: id, Rev: r.Rev, At: r.CreatedAt.Time})
		}
	}
	return out, nil
}

// Read implements moduleapi.MemoryPoint.
func (m MemoryPoint) Read(ctx context.Context, owner string) (int64, []usermemory.File, error) {
	rev, files, err := m.Store.Memory(ctx, owner)
	if errors.Is(err, ErrInvalidPack) {
		return 0, nil, fmt.Errorf("%w: %w", moduleapi.ErrMemoryRefused, err)
	}
	return rev, files, err
}

// ReadAt implements moduleapi.MemoryPoint.
func (m MemoryPoint) ReadAt(ctx context.Context, owner string, rev int64) ([]usermemory.File, error) {
	pack := MemoryPack(owner)
	if pack == "" {
		return nil, fmt.Errorf("%w: %w", moduleapi.ErrMemoryRefused, ErrInvalidPack)
	}
	tx, err := m.Store.db.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	q := m.Store.q.WithTx(tx)
	if _, err := q.GetRevision(ctx, sqlc.GetRevisionParams{Pack: pack, Rev: rev}); errors.Is(err, pgx.ErrNoRows) {
		return nil, moduleapi.ErrMemoryNoRevision
	} else if err != nil {
		return nil, err
	}
	t, err := revisionTree(ctx, q, pack, rev)
	return memoryFiles(t), err
}

// Rewrite implements moduleapi.MemoryPoint: by the owner's agent from w.Vessel, else by the owner.
func (m MemoryPoint) Rewrite(ctx context.Context, owner string, w moduleapi.MemoryWrite) (int64, []usermemory.File, error) {
	a := Author{ID: owner, Kind: KindHuman}
	if w.Vessel != "" {
		a = Author{ID: owner, Kind: KindAgent, Vessel: w.Vessel}
	}
	rev, files, err := m.Store.writeMemory(ctx, owner, a, w.Change,
		memoryWrite{label: cmp.Or(w.Label, "memory sync"), guarded: !w.Unguarded, base: w.Base})
	switch {
	case errors.Is(err, ErrMemoryTooLarge):
		return 0, nil, fmt.Errorf("%w: %w", moduleapi.ErrMemoryTooLarge, err)
	case errors.Is(err, ErrInvalidMemoryPath) || errors.Is(err, ErrInvalidPack):
		return 0, nil, fmt.Errorf("%w: %w", moduleapi.ErrMemoryRefused, err)
	}
	return rev, files, err
}

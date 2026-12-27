package dedup

import (
	"context"
	"errors"
	"log/slog"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Seer reports whether a key was already seen, recording it. *Set and *Shared implement it.
type Seer interface {
	Seen(key string) bool
}

const (
	sharedTimeout = 2 * time.Second
	pruneEvery    = time.Minute
)

// Shared is a Set every gateway replica sees: keys live in a Postgres table with
// columns (key text PRIMARY KEY, seen_at timestamptz NOT NULL) and an index on seen_at.
type Shared struct {
	pool     *pgxpool.Pool
	table    pgx.Identifier
	ttl      time.Duration
	fallback *Set
	pruned   atomic.Int64
	now      func() time.Time
}

// NewShared dedups over table in pool; a nil pool gives fallback alone. On a database
// error a key goes to fallback, so a Postgres outage degrades to per-replica dedup.
func NewShared(pool *pgxpool.Pool, table pgx.Identifier, ttl time.Duration, fallback *Set) Seer {
	if pool == nil {
		return fallback
	}
	return &Shared{pool: pool, table: table, ttl: ttl, fallback: fallback, now: time.Now}
}

// Seen records key now and reports whether it was recorded less than ttl ago.
func (s *Shared) Seen(key string) bool {
	ctx, cancel := context.WithTimeout(context.Background(), sharedTimeout)
	defer cancel()
	now := s.now()
	s.prune(ctx, now)
	t := s.table.Sanitize()
	// A row comes back only when the key is new or its last sighting expired.
	err := s.pool.QueryRow(ctx,
		`INSERT INTO `+t+` (key, seen_at) VALUES ($1, $2)
		 ON CONFLICT (key) DO UPDATE SET seen_at = EXCLUDED.seen_at WHERE `+t+`.seen_at < $3
		 RETURNING 1`,
		key, now, now.Add(-s.ttl)).Scan(new(int))
	switch {
	case err == nil:
		return false
	case errors.Is(err, pgx.ErrNoRows):
		return true
	default:
		slog.Warn("dedup: shared set unavailable; deduplicating on this replica only",
			"table", t, "error", err)
		return s.fallback.Seen(key)
	}
}

func (s *Shared) prune(ctx context.Context, now time.Time) {
	last := s.pruned.Load()
	if now.UnixNano()-last < int64(pruneEvery) || !s.pruned.CompareAndSwap(last, now.UnixNano()) {
		return
	}
	if _, err := s.pool.Exec(ctx, `DELETE FROM `+s.table.Sanitize()+` WHERE seen_at < $1`,
		now.Add(-s.ttl)); err != nil {
		slog.Warn("dedup: prune failed", "table", s.table.Sanitize(), "error", err)
	}
}

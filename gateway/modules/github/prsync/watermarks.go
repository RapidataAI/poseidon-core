package prsync

import (
	"context"
	"errors"
	"sync"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// EventWatermark records how far the external-PR sweeper has replayed one PR's events.
type EventWatermark struct {
	Seeded              bool
	LastReviewID        int64
	LastIssueCommentID  int64
	LastReviewCommentID int64
}

// WatermarkStore persists sweeper watermarks in github.pr_watermarks (or in memory when pool is nil).
type WatermarkStore struct {
	pool *pgxpool.Pool
	mu   sync.Mutex
	mem  map[wmKey]EventWatermark
}

type wmKey struct {
	repo   string
	number int
}

// NewWatermarkStore returns a Marks implementation over pool (in-memory when pool is nil).
func NewWatermarkStore(pool *pgxpool.Pool) *WatermarkStore {
	return &WatermarkStore{pool: pool, mem: map[wmKey]EventWatermark{}}
}

// Watermark returns the stored replay cursor for repo#number.
func (s *WatermarkStore) Watermark(ctx context.Context, repo string, number int) (EventWatermark, error) {
	if s.pool == nil {
		s.mu.Lock()
		defer s.mu.Unlock()
		return s.mem[wmKey{repo, number}], nil
	}
	var w EventWatermark
	err := s.pool.QueryRow(ctx, `
		SELECT events_synced_at IS NOT NULL, last_review_id, last_issue_comment_id, last_review_comment_id
		FROM github.pr_watermarks WHERE repo = $1 AND number = $2`,
		repo, int32(number)).Scan(&w.Seeded, &w.LastReviewID, &w.LastIssueCommentID, &w.LastReviewCommentID)
	if errors.Is(err, pgx.ErrNoRows) {
		return EventWatermark{}, nil
	}
	return w, err
}

// SeedWatermark marks repo#number as seeded if it has not been seeded yet.
func (s *WatermarkStore) SeedWatermark(ctx context.Context, repo string, number int, prURL string) error {
	if s.pool == nil {
		s.mu.Lock()
		defer s.mu.Unlock()
		k := wmKey{repo, number}
		w := s.mem[k]
		w.Seeded = true
		s.mem[k] = w
		return nil
	}
	_, err := s.pool.Exec(ctx, `
		INSERT INTO github.pr_watermarks (repo, number, url, events_synced_at)
		VALUES ($1, $2, $3, now())
		ON CONFLICT (repo, number) DO UPDATE
		SET events_synced_at = COALESCE(github.pr_watermarks.events_synced_at, now()),
		    url = CASE WHEN github.pr_watermarks.url = '' THEN EXCLUDED.url ELSE github.pr_watermarks.url END`,
		repo, int32(number), prURL)
	return err
}

// AdvanceWatermark moves repo#number's replay cursors forward monotonically.
func (s *WatermarkStore) AdvanceWatermark(ctx context.Context, repo string, number int, w EventWatermark) error {
	if s.pool == nil {
		s.mu.Lock()
		defer s.mu.Unlock()
		k := wmKey{repo, number}
		cur := s.mem[k]
		cur.Seeded = true
		cur.LastReviewID = max(cur.LastReviewID, w.LastReviewID)
		cur.LastIssueCommentID = max(cur.LastIssueCommentID, w.LastIssueCommentID)
		cur.LastReviewCommentID = max(cur.LastReviewCommentID, w.LastReviewCommentID)
		s.mem[k] = cur
		return nil
	}
	_, err := s.pool.Exec(ctx, `
		INSERT INTO github.pr_watermarks (
			repo, number, events_synced_at, last_review_id, last_issue_comment_id, last_review_comment_id
		)
		VALUES ($1, $2, now(), $3, $4, $5)
		ON CONFLICT (repo, number) DO UPDATE
		SET events_synced_at       = now(),
		    last_review_id         = GREATEST(github.pr_watermarks.last_review_id, EXCLUDED.last_review_id),
		    last_issue_comment_id  = GREATEST(github.pr_watermarks.last_issue_comment_id, EXCLUDED.last_issue_comment_id),
		    last_review_comment_id = GREATEST(github.pr_watermarks.last_review_comment_id, EXCLUDED.last_review_comment_id)`,
		repo, int32(number), w.LastReviewID, w.LastIssueCommentID, w.LastReviewCommentID)
	return err
}

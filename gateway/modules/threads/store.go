package threads

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/RapidataAI/poseidon-core/gateway/modules/threads/sqlc"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
	"github.com/RapidataAI/poseidon-core/pkg/threadsapi"
)

// Store is threadsapi.Store over threads.threads and threads.replies.
type Store struct {
	q *sqlc.Queries
}

var _ threadsapi.Store = (*Store)(nil)

// NewStore builds a Store over pool.
func NewStore(pool *pgxpool.Pool) *Store {
	return &Store{q: sqlc.New(pool)}
}

// Create implements threadsapi.Store.
func (s *Store) Create(ctx context.Context, t threadsapi.NewThread) (threadsapi.Thread, error) {
	anchor := []byte(t.Anchor)
	if len(anchor) == 0 {
		anchor = []byte("{}")
	}
	row, err := s.q.CreateThread(ctx, sqlc.CreateThreadParams{
		Subject:     t.Subject,
		Anchor:      anchor,
		Quote:       t.Quote,
		Body:        t.Body,
		AuthorEmail: moduleapi.NormalizeEmail(t.AuthorEmail),
		AuthorName:  t.AuthorName,
		VesselName:  t.VesselName,
	})
	if err != nil {
		return threadsapi.Thread{}, err
	}
	return thread(row), nil
}

// List implements threadsapi.Store.
func (s *Store) List(ctx context.Context, subject string, resolved bool) ([]threadsapi.Thread, error) {
	rows, err := s.q.ListThreads(ctx, sqlc.ListThreadsParams{Subject: subject, Resolved: resolved})
	if err != nil {
		return nil, err
	}
	out := make([]threadsapi.Thread, 0, len(rows))
	ids := make([]pgtype.UUID, 0, len(rows))
	for _, r := range rows {
		out = append(out, thread(r))
		ids = append(ids, r.ID)
	}
	return out, s.withReplies(ctx, out, ids)
}

// Get implements threadsapi.Store.
func (s *Store) Get(ctx context.Context, id string) (threadsapi.Thread, error) {
	uid, err := parseUUID(id)
	if err != nil {
		return threadsapi.Thread{}, threadsapi.ErrNotFound
	}
	row, err := s.q.GetThread(ctx, uid)
	if errors.Is(err, pgx.ErrNoRows) {
		return threadsapi.Thread{}, threadsapi.ErrNotFound
	}
	if err != nil {
		return threadsapi.Thread{}, err
	}
	out := []threadsapi.Thread{thread(row)}
	if err := s.withReplies(ctx, out, []pgtype.UUID{uid}); err != nil {
		return threadsapi.Thread{}, err
	}
	return out[0], nil
}

// Reply implements threadsapi.Store.
func (s *Store) Reply(ctx context.Context, id, kind, email, name, body string) (threadsapi.Reply, error) {
	uid, err := parseUUID(id)
	if err != nil {
		return threadsapi.Reply{}, threadsapi.ErrNotFound
	}
	row, err := s.q.AddReply(ctx, sqlc.AddReplyParams{
		ThreadID:    uid,
		AuthorKind:  kind,
		AuthorEmail: moduleapi.NormalizeEmail(email),
		AuthorName:  name,
		Body:        body,
	})
	if err != nil {
		return threadsapi.Reply{}, err
	}
	return reply(row), nil
}

// Resolve implements threadsapi.Store.
func (s *Store) Resolve(ctx context.Context, id, by string) error {
	uid, err := parseUUID(id)
	if err != nil {
		return threadsapi.ErrNotFound
	}
	if by != threadsapi.AuthorPoseidon {
		by = moduleapi.NormalizeEmail(by)
	}
	n, err := s.q.ResolveThread(ctx, sqlc.ResolveThreadParams{ID: uid, ResolvedBy: by})
	if err != nil {
		return err
	}
	if n == 0 {
		return threadsapi.ErrNotFound
	}
	return nil
}

func (s *Store) withReplies(ctx context.Context, out []threadsapi.Thread, ids []pgtype.UUID) error {
	if len(ids) == 0 {
		return nil
	}
	rows, err := s.q.ListReplies(ctx, ids)
	if err != nil {
		return err
	}
	at := make(map[string]int, len(out))
	for i, t := range out {
		at[t.ID] = i
	}
	for _, r := range rows {
		if i, ok := at[formatUUID(r.ThreadID)]; ok {
			out[i].Replies = append(out[i].Replies, reply(r))
		}
	}
	return nil
}

func thread(r sqlc.Thread) threadsapi.Thread {
	var resolved *time.Time
	if r.ResolvedAt.Valid {
		at := r.ResolvedAt.Time
		resolved = &at
	}
	return threadsapi.Thread{
		ID:          formatUUID(r.ID),
		Subject:     r.Subject,
		Anchor:      r.Anchor,
		Quote:       r.Quote,
		Body:        r.Body,
		AuthorEmail: r.AuthorEmail,
		AuthorName:  r.AuthorName,
		VesselName:  r.VesselName,
		CreatedAt:   r.CreatedAt.Time,
		ResolvedAt:  resolved,
		ResolvedBy:  r.ResolvedBy,
		Replies:     []threadsapi.Reply{},
	}
}

func reply(r sqlc.Reply) threadsapi.Reply {
	return threadsapi.Reply{
		ID:          formatUUID(r.ID),
		AuthorKind:  r.AuthorKind,
		AuthorEmail: r.AuthorEmail,
		AuthorName:  r.AuthorName,
		Body:        r.Body,
		CreatedAt:   r.CreatedAt.Time,
	}
}

func parseUUID(s string) (pgtype.UUID, error) {
	u, err := uuid.Parse(strings.TrimSpace(s))
	if err != nil {
		return pgtype.UUID{}, err
	}
	return pgtype.UUID{Bytes: u, Valid: true}, nil
}

func formatUUID(u pgtype.UUID) string {
	if !u.Valid {
		return ""
	}
	return uuid.UUID(u.Bytes).String()
}

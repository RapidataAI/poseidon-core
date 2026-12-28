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
	pool *pgxpool.Pool
	q    *sqlc.Queries
}

var (
	_ threadsapi.Store    = (*Store)(nil)
	_ threadsapi.Pictures = (*Store)(nil)
)

// NewStore builds a Store over pool.
func NewStore(pool *pgxpool.Pool) *Store {
	return &Store{pool: pool, q: sqlc.New(pool)}
}

// Create implements threadsapi.Store.
func (s *Store) Create(ctx context.Context, t threadsapi.NewThread) (threadsapi.Thread, error) {
	anchor := []byte(t.Anchor)
	if len(anchor) == 0 {
		anchor = []byte("{}")
	}
	var row sqlc.Thread
	var images []threadsapi.Image
	err := s.inTx(ctx, func(q *sqlc.Queries) (err error) {
		row, err = q.CreateThread(ctx, sqlc.CreateThreadParams{
			Subject:     t.Subject,
			Anchor:      anchor,
			Quote:       t.Quote,
			Body:        t.Body,
			AuthorEmail: moduleapi.NormalizeEmail(t.AuthorEmail),
			AuthorName:  t.AuthorName,
			VesselName:  t.VesselName,
		})
		if err != nil {
			return err
		}
		images, err = addImages(ctx, q, row.ID, pgtype.UUID{}, t.Images)
		return err
	})
	if err != nil {
		return threadsapi.Thread{}, err
	}
	out := thread(row)
	out.Images = images
	return out, nil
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
	if err := s.withReplies(ctx, out, ids); err != nil {
		return nil, err
	}
	return out, s.withImages(ctx, out, ids)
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
	if err := s.withImages(ctx, out, []pgtype.UUID{uid}); err != nil {
		return threadsapi.Thread{}, err
	}
	return out[0], nil
}

// Reply implements threadsapi.Store.
func (s *Store) Reply(ctx context.Context, id, kind, email, name, body string) (threadsapi.Reply, error) {
	r, _, err := s.ReplyWithImages(ctx, id, kind, email, name, body, nil)
	return r, err
}

// ReplyWithImages implements threadsapi.Pictures.
func (s *Store) ReplyWithImages(ctx context.Context, id, kind, email, name, body string,
	images []threadsapi.NewImage,
) (threadsapi.Reply, []threadsapi.Image, error) {
	uid, err := parseUUID(id)
	if err != nil {
		return threadsapi.Reply{}, nil, threadsapi.ErrNotFound
	}
	var row sqlc.Reply
	var added []threadsapi.Image
	err = s.inTx(ctx, func(q *sqlc.Queries) (err error) {
		row, err = q.AddReply(ctx, sqlc.AddReplyParams{
			ThreadID:    uid,
			AuthorKind:  kind,
			AuthorEmail: moduleapi.NormalizeEmail(email),
			AuthorName:  name,
			Body:        body,
		})
		if err != nil {
			return err
		}
		added, err = addImages(ctx, q, uid, row.ID, images)
		return err
	})
	if err != nil {
		return threadsapi.Reply{}, nil, err
	}
	return reply(row), added, nil
}

// Image implements threadsapi.Pictures.
func (s *Store) Image(ctx context.Context, id, imageID string) (threadsapi.Image, []byte, error) {
	tid, err := parseUUID(id)
	if err != nil {
		return threadsapi.Image{}, nil, threadsapi.ErrNotFound
	}
	iid, err := parseUUID(imageID)
	if err != nil {
		return threadsapi.Image{}, nil, threadsapi.ErrNotFound
	}
	row, err := s.q.GetImage(ctx, sqlc.GetImageParams{ID: iid, ThreadID: tid})
	if errors.Is(err, pgx.ErrNoRows) {
		return threadsapi.Image{}, nil, threadsapi.ErrNotFound
	}
	if err != nil {
		return threadsapi.Image{}, nil, err
	}
	img := threadsapi.Image{
		ID: formatUUID(row.ID), ReplyID: formatUUID(row.ReplyID), Filename: row.Filename, Mime: row.Mime,
	}
	return img, row.Data, nil
}

func (s *Store) inTx(ctx context.Context, fn func(q *sqlc.Queries) error) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := fn(s.q.WithTx(tx)); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func addImages(ctx context.Context, q *sqlc.Queries, threadID, replyID pgtype.UUID,
	images []threadsapi.NewImage,
) ([]threadsapi.Image, error) {
	out := make([]threadsapi.Image, 0, len(images))
	for _, img := range images {
		id, err := q.AddImage(ctx, sqlc.AddImageParams{
			ThreadID: threadID, ReplyID: replyID, Filename: img.Filename, Mime: img.Mime, Data: img.Data,
		})
		if err != nil {
			return nil, err
		}
		out = append(out, threadsapi.Image{
			ID: formatUUID(id), ReplyID: formatUUID(replyID), Filename: img.Filename, Mime: img.Mime,
		})
	}
	return out, nil
}

// withImages adds each thread's pictures, its replies' included.
func (s *Store) withImages(ctx context.Context, out []threadsapi.Thread, ids []pgtype.UUID) error {
	if len(ids) == 0 {
		return nil
	}
	rows, err := s.q.ListImages(ctx, ids)
	if err != nil {
		return err
	}
	at := make(map[string]int, len(out))
	for i, t := range out {
		at[t.ID] = i
	}
	for _, r := range rows {
		i, ok := at[formatUUID(r.ThreadID)]
		if !ok {
			continue
		}
		out[i].Images = append(out[i].Images, threadsapi.Image{
			ID: formatUUID(r.ID), ReplyID: formatUUID(r.ReplyID), Filename: r.Filename, Mime: r.Mime,
		})
	}
	return nil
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

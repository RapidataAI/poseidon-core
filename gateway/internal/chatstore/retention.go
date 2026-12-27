package chatstore

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/RapidataAI/poseidon-core/gateway/internal/db"
	"github.com/RapidataAI/poseidon-core/gateway/internal/db/sqlc"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
)

// ArchiveQuiet archives each active chat in quiet that no one pinned once it had no
// message and no agent turn for its duration (0 = at once), and returns how many it archived.
func (s *Store) ArchiveQuiet(ctx context.Context, quiet map[string]time.Duration) (int64, error) {
	arg := sqlc.ArchiveQuietChatsParams{}
	for id, d := range quiet {
		cid, err := parseChatID(id)
		if err != nil {
			continue
		}
		arg.Ids = append(arg.Ids, cid)
		arg.QuietSecs = append(arg.QuietSecs, max(d, 0).Seconds())
	}
	if len(arg.Ids) == 0 {
		return 0, nil
	}
	return s.q.ArchiveQuietChats(ctx, arg)
}

// Surface puts chat id back in its author's sidebar, unread; moduleapi.ErrNoChat when there is none.
func (s *Store) Surface(ctx context.Context, id string) error {
	cid, err := parseChatID(id)
	if err != nil {
		return moduleapi.ErrNoChat
	}
	if _, err := s.q.SurfaceChat(ctx, cid); errors.Is(err, pgx.ErrNoRows) {
		return moduleapi.ErrNoChat
	} else if err != nil {
		return err
	}
	return nil
}

// MarkUnreadSince makes chat id unread for userID unless they read it after since;
// moduleapi.ErrNoChat for a malformed id.
func (s *Store) MarkUnreadSince(ctx context.Context, id, userID string, since time.Time) error {
	cid, err := parseChatID(id)
	if err != nil {
		return moduleapi.ErrNoChat
	}
	uid, err := db.ParseUUID(userID)
	if err != nil {
		return nil
	}
	return s.q.MarkChatUnreadSince(ctx, sqlc.MarkChatUnreadSinceParams{
		ChatID: cid, UserID: uid, Since: pgtype.Timestamptz{Time: since, Valid: true},
	})
}

// MarkDone sets or clears chat id's completed_at; moduleapi.ErrNoChat for a malformed id.
func (s *Store) MarkDone(ctx context.Context, id string, done bool) error {
	cid, err := parseChatID(id)
	if err != nil {
		return moduleapi.ErrNoChat
	}
	if done {
		return s.q.CompleteChat(ctx, cid)
	}
	return s.q.ReopenChat(ctx, cid)
}

func uuids(ids []string) []pgtype.UUID {
	out := make([]pgtype.UUID, 0, len(ids))
	for _, id := range ids {
		if u, err := db.ParseUUID(id); err == nil {
			out = append(out, u)
		}
	}
	return out
}

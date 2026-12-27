package chatstore

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/RapidataAI/poseidon-core/gateway/internal/db"
	"github.com/RapidataAI/poseidon-core/gateway/internal/db/sqlc"
	"github.com/RapidataAI/poseidon-core/pkg/blobstore"
)

// Attachment is a friendly, pgtype-free view of one stored attachment; OpenAttachment reads its bytes.
type Attachment struct {
	ID       string
	AuthorID string
	ChatID   string
	Vessel   string
	Mime     string
	Filename string
	// Size is the byte count, or -1 when unknown.
	Size int64
	// inline holds the bytes of a row the move to the blob store has not reached yet.
	inline []byte
}

// ErrAttachmentsOff is an upload on a deployment with no attachments blob store configured.
var ErrAttachmentsOff = errors.New("chatstore: no attachments blob store is configured")

// AcceptsAttachments reports whether SaveAttachment has a blob store to keep bytes in.
func (s *Store) AcceptsAttachments() bool { return s.Attachments != nil }

// SaveAttachment stores an uploaded file up front (composer paste/drop), unbound to any chat: its
// bytes in the attachments blob store under a new id, then the row. It returns that id, which the
// composer carries until the message is sent (then BindAttachments claims it).
func (s *Store) SaveAttachment(ctx context.Context, authorID, mime, filename string, data []byte) (string, error) {
	if s.Attachments == nil {
		return "", ErrAttachmentsOff
	}
	aid, err := db.ParseUUID(authorID)
	if err != nil {
		return "", err
	}
	if strings.TrimSpace(mime) == "" {
		return "", errors.New("chatstore: SaveAttachment requires a mime type")
	}
	if len(data) == 0 {
		return "", errors.New("chatstore: SaveAttachment requires non-empty data")
	}
	key := uuid.NewString()
	id, err := db.ParseUUID(key)
	if err != nil {
		return "", err
	}
	if _, err := s.Attachments.Put(ctx, key, bytes.NewReader(data), blobstore.PutOptions{ContentType: mime}); err != nil {
		return "", fmt.Errorf("chatstore: store attachment bytes: %w", err)
	}
	err = s.q.InsertAttachment(ctx, sqlc.InsertAttachmentParams{
		ID:       id,
		AuthorID: aid,
		Mime:     mime,
		Filename: nullStr(filename),
		Size:     new(int64(len(data))),
	})
	if err != nil {
		_ = s.Attachments.Delete(context.WithoutCancel(ctx), key)
		return "", err
	}
	return key, nil
}

// BindAttachments claims a user's still-unbound uploads for a chat on send,
// stamping chat_id + the host vessel onto exactly the rows the caller owns that
// aren't already bound. Unknown / already-bound / other-users' ids are silently
// skipped by the query's guard, so it's safe to call with whatever id list the
// client sent. No-op (nil) when ids is empty.
func (s *Store) BindAttachments(ctx context.Context, chatID, vessel, authorID string, ids []string) error {
	if len(ids) == 0 {
		return nil
	}
	cid, err := parseChatID(chatID)
	if err != nil {
		return err
	}
	aid, err := db.ParseUUID(authorID)
	if err != nil {
		return err
	}
	parsed := make([]pgtype.UUID, 0, len(ids))
	for _, id := range ids {
		u, err := db.ParseUUID(id)
		if err != nil {
			continue // a malformed id can't match a row; skip it rather than fail the bind
		}
		parsed = append(parsed, u)
	}
	if len(parsed) == 0 {
		return nil
	}
	return s.q.BindAttachments(ctx, sqlc.BindAttachmentsParams{
		ChatID:   &cid,
		Vessel:   nullStr(vessel),
		Ids:      parsed,
		AuthorID: aid,
	})
}

// RebindAttachments moves attachments already bound to chatID and oldVessel onto newVessel.
func (s *Store) RebindAttachments(ctx context.Context, chatID, oldVessel, newVessel, authorID string, ids []string) error {
	if len(ids) == 0 {
		return nil
	}
	cid, err := parseChatID(chatID)
	if err != nil {
		return err
	}
	aid, err := db.ParseUUID(authorID)
	if err != nil {
		return err
	}
	parsed := make([]pgtype.UUID, 0, len(ids))
	for _, id := range ids {
		if u, err := db.ParseUUID(id); err == nil {
			parsed = append(parsed, u)
		}
	}
	if len(parsed) == 0 {
		return nil
	}
	_, err = s.db.Pool.Exec(ctx,
		`UPDATE message_attachments SET vessel = $1 WHERE id = ANY($2::uuid[]) AND author_id = $3 AND chat_id = $4 AND vessel = $5`,
		nullStr(newVessel), parsed, aid, cid, nullStr(oldVessel))
	return err
}

// unsentGrace is how long an upload may wait for its message; the dashboard's outbox gives up after a day too.
const unsentGrace = 24 * time.Hour

// DeleteUnsentAttachments deletes the uploads no message sent and no chat claimed, made before
// before, and returns how many it deleted; SweepAttachmentBlobs drops their bytes.
func (s *Store) DeleteUnsentAttachments(ctx context.Context, before time.Time) (int64, error) {
	return s.q.DeleteUnsentAttachments(ctx, pgtype.Timestamptz{Time: before, Valid: true})
}

// SweepUnsentAttachments hourly deletes the uploads that waited longer than unsentGrace for a message,
// and the blobs no row names.
func (s *Store) SweepUnsentAttachments(ctx context.Context, log *slog.Logger) {
	tick := time.NewTicker(time.Hour)
	defer tick.Stop()
	for {
		if n, err := s.DeleteUnsentAttachments(ctx, time.Now().Add(-unsentGrace)); err != nil && ctx.Err() == nil {
			log.WarnContext(ctx, "chat: could not sweep unsent uploads", "err", err)
		} else if n > 0 {
			log.InfoContext(ctx, "chat: swept unsent uploads", "deleted", n)
		}
		if n, err := s.SweepAttachmentBlobs(ctx, time.Now().Add(-blobGrace)); err != nil && ctx.Err() == nil {
			log.WarnContext(ctx, "chat: could not sweep attachment blobs", "err", err)
		} else if n > 0 {
			log.InfoContext(ctx, "chat: swept attachment blobs no row names", "deleted", n)
		}
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

// GetAttachment loads an attachment's metadata by id; OpenAttachment reads its bytes. ok is false
// (with a nil error) when the id is malformed or no such row exists. The owner / bound-vessel
// authorization is the caller's, before it opens the bytes.
func (s *Store) GetAttachment(ctx context.Context, id string) (Attachment, bool, error) {
	aid, err := db.ParseUUID(id)
	if err != nil {
		return Attachment{}, false, nil
	}
	row, err := s.q.GetAttachment(ctx, aid)
	if errors.Is(err, pgx.ErrNoRows) {
		return Attachment{}, false, nil
	}
	if err != nil {
		return Attachment{}, false, err
	}
	att := Attachment{
		ID:       db.FormatUUID(row.ID),
		AuthorID: db.FormatUUID(row.AuthorID),
		ChatID:   strVal(row.ChatID),
		Vessel:   strVal(row.Vessel),
		Mime:     row.Mime,
		Filename: strVal(row.Filename),
		Size:     -1,
		inline:   row.Data,
	}
	if row.Size != nil {
		att.Size = *row.Size
	}
	if row.Data != nil {
		att.Size = int64(len(row.Data))
	}
	return att, true, nil
}

// OpenAttachment opens att's bytes, which the caller closes; ok is false (with a nil error) when
// neither its row nor the blob store holds them.
func (s *Store) OpenAttachment(ctx context.Context, att Attachment) (io.ReadCloser, bool, error) {
	if att.inline != nil {
		return io.NopCloser(bytes.NewReader(att.inline)), true, nil
	}
	if s.Attachments == nil {
		return nil, false, nil
	}
	body, err := s.Attachments.Open(ctx, att.ID, 0, -1)
	if errors.Is(err, blobstore.ErrNotFound) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	return body, true, nil
}

// moveBatch is how many rows one pass of MoveAttachmentBytes lists; each row's bytes load alone.
const moveBatch = 50

// MoveAttachmentBytes copies the bytes every row still holds into the attachments blob store and
// clears them from the row, logging how many rows remain (with none left, only when report says);
// nil once none do, or with no store.
func (s *Store) MoveAttachmentBytes(ctx context.Context, log *slog.Logger, report bool) error {
	left, err := s.q.CountAttachmentsHoldingBytes(ctx)
	if err != nil {
		return err
	}
	if s.Attachments == nil {
		if left > 0 {
			log.WarnContext(ctx, "chat: attachments still hold bytes in Postgres and no attachments blob store is configured",
				"remaining", left)
		}
		return nil
	}
	if left > 0 || report {
		log.InfoContext(ctx, "chat: attachment bytes left in Postgres", "remaining", left)
	}
	for left > 0 {
		ids, err := s.q.ListAttachmentsHoldingBytes(ctx, moveBatch)
		if err != nil || len(ids) == 0 {
			return err
		}
		for _, id := range ids {
			if err := s.moveAttachmentBytes(ctx, id); err != nil {
				return fmt.Errorf("attachment %s: %w", db.FormatUUID(id), err)
			}
		}
		if left, err = s.q.CountAttachmentsHoldingBytes(ctx); err != nil {
			return err
		}
		log.InfoContext(ctx, "chat: attachment bytes left in Postgres", "remaining", left)
	}
	return nil
}

func (s *Store) moveAttachmentBytes(ctx context.Context, id pgtype.UUID) error {
	row, err := s.q.GetAttachmentBytes(ctx, id)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	key := db.FormatUUID(id)
	if _, err := s.Attachments.Put(ctx, key, bytes.NewReader(row.Data), blobstore.PutOptions{ContentType: row.Mime}); err != nil {
		return err
	}
	return s.q.ClearAttachmentBytes(ctx, id)
}

// blobGrace is how old a blob without a row must be before the sweep deletes it, so an upload whose
// row is still being inserted keeps its bytes.
const blobGrace = time.Hour

// blobPage is how many blob keys one SweepAttachmentBlobs page lists and checks in one query.
const blobPage = 500

// SweepAttachmentBlobs deletes every blob written before before that no row names: a swept
// upload's, a deleted message's (its rows cascade) or one whose row insert failed.
func (s *Store) SweepAttachmentBlobs(ctx context.Context, before time.Time) (int, error) {
	if s.Attachments == nil {
		return 0, nil
	}
	deleted, after := 0, ""
	for {
		keys, err := s.Attachments.List(ctx, "", after, blobPage)
		if err != nil || len(keys) == 0 {
			return deleted, err
		}
		after = keys[len(keys)-1]
		ids, named := make([]pgtype.UUID, 0, len(keys)), make([]string, 0, len(keys))
		for _, k := range keys {
			// Only a uuid key is an attachment's: a store sharing the bucket root keeps its own.
			if id, err := db.ParseUUID(k); err == nil && db.FormatUUID(id) == k {
				ids, named = append(ids, id), append(named, k)
			}
		}
		existing, err := s.q.ExistingAttachmentIDs(ctx, ids)
		if err != nil {
			return deleted, err
		}
		keep := make(map[string]bool, len(existing))
		for _, id := range existing {
			keep[db.FormatUUID(id)] = true
		}
		for _, k := range named {
			if keep[k] {
				continue
			}
			attrs, err := s.Attachments.Attrs(ctx, k)
			if errors.Is(err, blobstore.ErrNotFound) || (err == nil && !attrs.Updated.Before(before)) {
				continue
			}
			if err == nil {
				err = s.Attachments.Delete(ctx, k)
			}
			if err != nil {
				return deleted, err
			}
			deleted++
		}
	}
}

// ChatShowsAttachment reports whether chatID carries a copy of the message an
// attachment bound to another chat was sent with — a fork's or a restore's transcript.
func (s *Store) ChatShowsAttachment(ctx context.Context, chatID, attachmentID string) (bool, error) {
	cid, err := parseChatID(chatID)
	if err != nil {
		return false, nil
	}
	aid, err := db.ParseUUID(attachmentID)
	if err != nil {
		return false, nil
	}
	return s.q.ChatShowsAttachment(ctx, sqlc.ChatShowsAttachmentParams{AttachmentID: aid, ChatID: cid})
}

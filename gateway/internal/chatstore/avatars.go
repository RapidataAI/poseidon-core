package chatstore

import (
	"context"
	"errors"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/RapidataAI/poseidon-core/gateway/internal/db"
	"github.com/RapidataAI/poseidon-core/gateway/internal/db/sqlc"
	"github.com/RapidataAI/poseidon-core/gateway/internal/identity"
)

// unixSeconds renders a timestamptz as unix seconds (0 when NULL); used as the
// avatar cache-buster the dashboard appends to the serve URL.
func unixSeconds(ts pgtype.Timestamptz) int64 {
	if !ts.Valid {
		return 0
	}
	return ts.Time.Unix()
}

// Avatar is a friendly view of a user's stored profile image.
type Avatar struct {
	Data    []byte
	Mime    string
	Version int64 // avatar_updated_at as unix seconds; the dashboard's cache-buster
}

// AvatarOwner names one user that has an avatar, plus the version the dashboard
// uses to bust its cache.
type AvatarOwner struct {
	Email   string
	Version int64
}

// SetAvatar stores or replaces a user's profile avatar.
func (s *Store) SetAvatar(ctx context.Context, userID, mime string, data []byte) error {
	uid, err := db.ParseUUID(userID)
	if err != nil {
		return err
	}
	if strings.TrimSpace(mime) == "" {
		return errors.New("chatstore: SetAvatar requires a mime type")
	}
	if len(data) == 0 {
		return errors.New("chatstore: SetAvatar requires non-empty data")
	}
	return s.q.SetUserAvatar(ctx, sqlc.SetUserAvatarParams{
		ID:         uid,
		AvatarData: data,
		AvatarMime: nullStr(mime),
	})
}

// ClearAvatar removes a user's profile avatar.
func (s *Store) ClearAvatar(ctx context.Context, userID string) error {
	uid, err := db.ParseUUID(userID)
	if err != nil {
		return err
	}
	return s.q.ClearUserAvatar(ctx, uid)
}

// GetAvatarByEmail loads a user's avatar by email; ok is false when unknown or unset.
func (s *Store) GetAvatarByEmail(ctx context.Context, email string) (Avatar, bool, error) {
	row, err := s.q.GetUserAvatarByEmail(ctx, identity.Normalize(email))
	if errors.Is(err, pgx.ErrNoRows) {
		return Avatar{}, false, nil
	}
	if err != nil {
		return Avatar{}, false, err
	}
	if len(row.AvatarData) == 0 {
		return Avatar{}, false, nil
	}
	return Avatar{Data: row.AvatarData, Mime: strVal(row.AvatarMime), Version: unixSeconds(row.AvatarUpdatedAt)}, true, nil
}

// AvatarOwners lists every user with a stored avatar and its cache-buster version.
func (s *Store) AvatarOwners(ctx context.Context) ([]AvatarOwner, error) {
	rows, err := s.q.ListUsersWithAvatar(ctx)
	if err != nil {
		return nil, err
	}
	owners := make([]AvatarOwner, 0, len(rows))
	for _, r := range rows {
		owners = append(owners, AvatarOwner{Email: r.Email, Version: unixSeconds(r.AvatarUpdatedAt)})
	}
	return owners, nil
}

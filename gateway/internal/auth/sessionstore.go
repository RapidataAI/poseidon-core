package auth

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/RapidataAI/poseidon-core/gateway/internal/db"
	"github.com/RapidataAI/poseidon-core/gateway/internal/db/sqlc"
)

// PostgresSessions is the SessionStore on the gateway database's auth_sessions table.
type PostgresSessions struct {
	pool *pgxpool.Pool
	q    *sqlc.Queries
}

// NewPostgresSessions builds the store over database's pool.
func NewPostgresSessions(database *db.DB) *PostgresSessions {
	return &PostgresSessions{pool: database.Pool, q: sqlc.New(database.Pool)}
}

func ts(t time.Time) pgtype.Timestamptz { return pgtype.Timestamptz{Time: t, Valid: true} }

func (p *PostgresSessions) Create(ctx context.Context, tokenHash []byte, u User, refreshToken string, expiresAt time.Time) error {
	uid, err := db.ParseUUID(u.ID)
	if err != nil {
		return fmt.Errorf("auth session for user %q: %w", u.ID, err)
	}
	return p.q.CreateAuthSession(ctx, sqlc.CreateAuthSessionParams{
		TokenHash: tokenHash, UserID: uid, Sub: u.Sub, Email: u.Email, Name: u.Name,
		RefreshToken: refreshToken, ExpiresAt: ts(expiresAt),
	})
}

func (p *PostgresSessions) Get(ctx context.Context, tokenHash []byte, prevValidSince time.Time) (Session, bool, error) {
	row, err := p.q.GetAuthSession(ctx, sqlc.GetAuthSessionParams{TokenHash: tokenHash, PrevValidSince: ts(prevValidSince)})
	if errors.Is(err, pgx.ErrNoRows) {
		return Session{}, false, nil
	}
	if err != nil {
		return Session{}, false, err
	}
	return Session{
		ID:          row.ID,
		User:        User{ID: db.FormatUUID(row.UserID), Sub: row.Sub, Email: row.Email, Name: row.Name},
		Current:     row.Current,
		ExpiresAt:   row.ExpiresAt.Time,
		ValidatedAt: row.ValidatedAt.Time,
		RotatedAt:   row.RotatedAt.Time,
	}, true, nil
}

func (p *PostgresSessions) GetByID(ctx context.Context, id int64) (Session, bool, error) {
	row, err := p.q.GetAuthSessionByID(ctx, id)
	if errors.Is(err, pgx.ErrNoRows) {
		return Session{}, false, nil
	}
	if err != nil {
		return Session{}, false, err
	}
	return Session{
		ID:          row.ID,
		User:        User{ID: db.FormatUUID(row.UserID), Sub: row.Sub, Email: row.Email, Name: row.Name},
		Current:     true,
		ExpiresAt:   row.ExpiresAt.Time,
		ValidatedAt: row.ValidatedAt.Time,
		RotatedAt:   row.RotatedAt.Time,
	}, true, nil
}

func (p *PostgresSessions) SpendTicket(ctx context.Context, nonce string, expiresAt time.Time) (bool, error) {
	n, err := p.q.SpendAuthHostTicket(ctx, sqlc.SpendAuthHostTicketParams{Nonce: nonce, ExpiresAt: ts(expiresAt)})
	return n == 1, err
}

func (p *PostgresSessions) Rotate(ctx context.Context, id int64, current, next []byte, dueBefore time.Time) (bool, error) {
	n, err := p.q.RotateAuthSession(ctx, sqlc.RotateAuthSessionParams{
		ID: id, CurrentHash: current, NextHash: next, DueBefore: ts(dueBefore),
	})
	return n == 1, err
}

func (p *PostgresSessions) Delete(ctx context.Context, id int64) error {
	return p.q.DeleteAuthSession(ctx, id)
}

func (p *PostgresSessions) ListDue(ctx context.Context, before, activeSince time.Time, skipIDs []int64, limit int) ([]DueSession, error) {
	rows, err := p.q.ListDueAuthSessions(ctx, sqlc.ListDueAuthSessionsParams{
		Before: ts(before), ActiveSince: ts(activeSince), SkipIds: skipIDs, MaxRows: int32(limit),
	})
	if err != nil {
		return nil, err
	}
	out := make([]DueSession, len(rows))
	for i, r := range rows {
		out[i] = DueSession{ID: r.ID, Email: r.Email, UserID: r.UserID}
	}
	return out, nil
}

func (p *PostgresSessions) Refresh(ctx context.Context, id int64, dueBefore time.Time, redeem func(sealed string) (string, error)) (bool, error) {
	tx, err := p.pool.Begin(ctx)
	if err != nil {
		return false, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	q := p.q.WithTx(tx)
	if locked, err := q.TryLockAuthSessionRefresh(ctx, id); err != nil || !locked {
		return false, err
	}
	sealed, err := q.GetDueAuthSessionRefreshToken(ctx, sqlc.GetDueAuthSessionRefreshTokenParams{ID: id, DueBefore: ts(dueBefore)})
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	next, err := redeem(sealed)
	if err != nil {
		return true, err
	}
	if err := q.MarkAuthSessionValidated(ctx, sqlc.MarkAuthSessionValidatedParams{ID: id, RefreshToken: next}); err != nil {
		return true, err
	}
	return true, tx.Commit(ctx)
}

func (p *PostgresSessions) DeleteEnded(ctx context.Context, inactiveBefore, graceBefore time.Time) (int64, error) {
	var grace pgtype.Timestamptz
	if !graceBefore.IsZero() {
		grace = ts(graceBefore)
	}
	return p.q.DeleteEndedAuthSessions(ctx, sqlc.DeleteEndedAuthSessionsParams{
		InactiveBefore: ts(inactiveBefore), GraceBefore: grace,
	})
}

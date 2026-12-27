package chatstore

import (
	"context"
	"errors"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/RapidataAI/poseidon-core/gateway/internal/db"
	"github.com/RapidataAI/poseidon-core/gateway/internal/db/sqlc"
)

// SidebarRules is userID's own layer of sidebar rules, "" when they wrote none.
func (s *Store) SidebarRules(ctx context.Context, userID string) (string, error) {
	uid, err := db.ParseUUID(strings.TrimSpace(userID))
	if err != nil {
		return "", nil
	}
	row, err := s.q.GetSidebarRules(ctx, uid)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	return row.Src, err
}

// SetSidebarRules stores src as userID's own layer of sidebar rules.
func (s *Store) SetSidebarRules(ctx context.Context, userID, src string) error {
	uid, err := db.ParseUUID(strings.TrimSpace(userID))
	if err != nil {
		return err
	}
	return s.q.PutSidebarRules(ctx, sqlc.PutSidebarRulesParams{UserID: uid, Src: src})
}

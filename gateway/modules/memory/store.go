package memory

import (
	"context"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/RapidataAI/poseidon-core/gateway/modules/memory/sqlc"
)

type store struct{ pool *pgxpool.Pool }

// last is each owner's latest dream, by users.id.
func (s *store) last(ctx context.Context) (map[string]sqlc.Dream, error) {
	rows, err := sqlc.New(s.pool).ListDreams(ctx)
	if err != nil {
		return nil, err
	}
	out := make(map[string]sqlc.Dream, len(rows))
	for _, r := range rows {
		out[r.OwnerID] = r
	}
	return out, nil
}

func (s *store) started(ctx context.Context, tx pgx.Tx, owner string, rev int64, vessel string) error {
	return sqlc.New(tx).PutDream(ctx, sqlc.PutDreamParams{OwnerID: owner, Rev: rev, Vessel: vessel})
}

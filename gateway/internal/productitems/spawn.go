package productitems

import (
	"context"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/RapidataAI/poseidon-core/gateway/internal/db"
	"github.com/RapidataAI/poseidon-core/gateway/internal/db/sqlc"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
)

// SpawnedWork is a vessel a spawn tracks as building work from its first tick, on a fresh
// card. Title and Brief are stored as given; Owner names the vessel's identity.
type SpawnedWork struct {
	VesselName   string
	Title, Brief string
	OwnerID      pgtype.UUID
	Owner        moduleapi.Person
}

// TrackSpawnedTx writes the vessel's row into tx and runs the work hooks, the tracking half
// of a spawn that owns the transaction; it returns the new card's id.
func (s *Store) TrackSpawnedTx(ctx context.Context, tx pgx.Tx, in SpawnedWork) (pgtype.UUID, error) {
	building := defaultStatus
	cardID := pgtype.UUID{Bytes: uuid.New(), Valid: true}
	if err := s.q.WithTx(tx).CreateVesselLink(ctx, sqlc.CreateVesselLinkParams{
		Name: in.VesselName, OwnerID: in.OwnerID, WorkState: &building,
		CardID: cardID,
	}); err != nil {
		return pgtype.UUID{}, err
	}
	s.runHooks(ctx, tx, moduleapi.WorkEvent{CardID: db.FormatUUID(cardID), Vessel: in.VesselName,
		Origin: moduleapi.OriginSpawn, Title: in.Title, Brief: in.Brief, Owner: in.Owner})
	return cardID, nil
}

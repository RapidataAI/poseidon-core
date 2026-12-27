// Package renovate is github.renovate_triages, the Renovate triage ledger: a PR's lifetime session
// budget, the commit its latest triage was for and the vessel running it.
package renovate

import (
	"context"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/RapidataAI/poseidon-core/gateway/modules/github/sqlc"
)

// Store reads and writes github.renovate_triages.
type Store struct {
	q *sqlc.Queries
}

// New builds a Store over pool.
func New(pool *pgxpool.Pool) *Store {
	return &Store{q: sqlc.New(pool)}
}

// Claim reserves one triage session for (repo, number) at headSHA. It is atomic,
// so two check suites failing at once on the same commit claim it only once.
func (s *Store) Claim(ctx context.Context, repo string, number int, headSHA string, maxSessions int) (bool, error) {
	rows, err := s.q.ClaimRenovateTriage(ctx, sqlc.ClaimRenovateTriageParams{
		Repo: repo, Number: int32(number), HeadSha: headSHA, MaxSessions: int32(maxSessions),
	})
	return len(rows) > 0, err
}

// Release returns a claim whose spawn failed, unless a vessel was already bound.
func (s *Store) Release(ctx context.Context, repo string, number int, headSHA string) error {
	return s.q.ReleaseRenovateTriage(ctx, sqlc.ReleaseRenovateTriageParams{
		Repo: repo, Number: int32(number), HeadSha: headSHA,
	})
}

// Bind records the vessel spawned for the claim at headSHA.
func (s *Store) Bind(ctx context.Context, repo string, number int, headSHA, vessel string) error {
	return s.q.BindRenovateTriage(ctx, sqlc.BindRenovateTriageParams{
		Repo: repo, Number: int32(number), HeadSha: headSHA, VesselName: vessel,
	})
}

// LastVessel is the vessel of the PR's latest triage, "" when there is none.
func (s *Store) LastVessel(ctx context.Context, repo string, number int) (string, error) {
	rows, err := s.q.RenovateTriageVessel(ctx, sqlc.RenovateTriageVesselParams{Repo: repo, Number: int32(number)})
	if err != nil || len(rows) == 0 {
		return "", err
	}
	return rows[0], nil
}

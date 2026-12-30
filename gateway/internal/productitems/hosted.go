package productitems

import (
	"context"
	"fmt"
	"strings"

	"github.com/RapidataAI/poseidon-core/gateway/internal/db"
	"github.com/RapidataAI/poseidon-core/gateway/internal/db/sqlc"
)

// HostVessel records that vessel's CR exists, owned by ownerID. An owner who never
// signed in gets no row; MarkVesselGone still records the vessel when it goes.
func (s *Store) HostVessel(ctx context.Context, vessel, ownerID string) error {
	if strings.TrimSpace(ownerID) == "" {
		return nil
	}
	uid, err := db.ParseUUID(strings.TrimSpace(ownerID))
	if err != nil {
		return fmt.Errorf("productitems: owner %q is not a user id: %w", ownerID, err)
	}
	return s.q.HostVessel(ctx, sqlc.HostVesselParams{Name: vessel, OwnerID: uid})
}

// MarkVesselGone records that vessel's CR was deleted.
func (s *Store) MarkVesselGone(ctx context.Context, vessel string) error {
	return s.q.MarkVesselGone(ctx, vessel)
}

// SweepGoneVessels marks gone every vessel row, and every vessel a chat names, whose CR is
// not in present. present must be a synced list: an empty one marks every vessel gone.
func (s *Store) SweepGoneVessels(ctx context.Context, present []string) (int64, error) {
	if present == nil {
		present = []string{}
	}
	marked, err := s.q.MarkVesselsGoneExcept(ctx, present)
	if err != nil {
		return 0, err
	}
	added, err := s.q.InsertGoneChatVessels(ctx, present)
	return marked + added, err
}

// SpawnFailure is why vessel's requested spawn has not been applied yet, "" while nothing failed.
func (s *Store) SpawnFailure(ctx context.Context, vessel string) (string, error) {
	return s.q.SpawnFailure(ctx, vessel)
}

// GoneVessels reports which of vessels are gone.
func (s *Store) GoneVessels(ctx context.Context, vessels []string) (map[string]bool, error) {
	names, err := s.q.GoneVessels(ctx, vessels)
	if err != nil {
		return nil, err
	}
	gone := make(map[string]bool, len(names))
	for _, n := range names {
		gone[n] = true
	}
	return gone, nil
}

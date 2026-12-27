package chatstore

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/RapidataAI/poseidon-core/gateway/internal/db"
	"github.com/RapidataAI/poseidon-core/gateway/internal/db/sqlc"
	"github.com/RapidataAI/poseidon-core/pkg/sharedpolicy"
)

// VesselName is the vessel hosting the chat's session, "" when it has none.
func (r ChatRecord) VesselName() string {
	return r.Vessel
}

// UserChatRole is userID's role on the chat: ShareCollaborator, ShareViewer, or "" for none.
func (s *Store) UserChatRole(ctx context.Context, chatID, userID string) (string, error) {
	cid, err := parseChatID(chatID)
	if err != nil {
		return "", nil
	}
	u, ok, err := s.userByID(ctx, userID)
	if err != nil || !ok {
		return "", err
	}
	return s.q.UserChatRole(ctx, sqlc.UserChatRoleParams{ChatID: cid, UserID: u.ID})
}

// UserVesselRole is UserChatRole's best answer over every chat the vessel hosts.
func (s *Store) UserVesselRole(ctx context.Context, vessel, userID string) (string, error) {
	u, ok, err := s.userByID(ctx, userID)
	if err != nil || !ok {
		return "", err
	}
	return s.q.UserVesselRole(ctx, sqlc.UserVesselRoleParams{VesselName: vessel, UserID: u.ID})
}

// VesselGranteeIDs is everyone UserVesselRole makes a collaborator on the vessel.
func (s *Store) VesselGranteeIDs(ctx context.Context, vessel string) ([]string, error) {
	return s.q.VesselGranteeIDs(ctx, vessel)
}

// VesselGrantees is VesselGranteeIDs as people, ordered for display.
func (s *Store) VesselGrantees(ctx context.Context, vessel string) ([]UserSummary, error) {
	ids, err := s.q.VesselGranteeIDs(ctx, vessel)
	if err != nil || len(ids) == 0 {
		return nil, err
	}
	rows, err := s.q.GetUsersByIDs(ctx, uuids(ids))
	if err != nil {
		return nil, err
	}
	out := make([]UserSummary, 0, len(rows))
	for _, r := range rows {
		out = append(out, UserSummary{ID: db.FormatUUID(r.ID), Email: r.Email, Name: r.DisplayName})
	}
	slices.SortFunc(out, func(a, b UserSummary) int {
		return cmp.Compare(cmp.Or(a.Name, a.Email), cmp.Or(b.Name, b.Email))
	})
	return out, nil
}

// VesselHasRelayedTurns reports whether a relayed sender other than ownerID prompted the vessel.
func (s *Store) VesselHasRelayedTurns(ctx context.Context, vessel, ownerID string) (bool, error) {
	return s.q.VesselHasRelayedTurns(ctx, sqlc.VesselHasRelayedTurnsParams{VesselName: vessel, OwnerID: ownerID})
}

// VesselOwnerID is the owner on vessel's row; ok is false when it has none.
func (s *Store) VesselOwnerID(ctx context.Context, vessel string) (id string, ok bool, err error) {
	id, err = s.q.VesselOwnerID(ctx, vessel)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", false, nil
	}
	return id, err == nil, err
}

// SharedPolicyState is the raw DB state used to resolve a vessel's effective shared policy.
type SharedPolicyState struct {
	Shared              bool
	VesselOwnerMismatch bool
	VesselPolicy        []byte
	UserPolicy          []byte
}

// VesselSharedPolicyState reads shared status and raw policy overrides for vessel/ownerID in one query.
func (s *Store) VesselSharedPolicyState(ctx context.Context, vessel, ownerID string) (SharedPolicyState, error) {
	uid, err := db.ParseUUID(ownerID)
	if err != nil {
		return SharedPolicyState{}, err
	}
	row, err := s.q.VesselSharedPolicyState(ctx, sqlc.VesselSharedPolicyStateParams{
		VesselName: vessel,
		OwnerID:    uid,
	})
	if err != nil {
		return SharedPolicyState{}, err
	}
	return SharedPolicyState{
		Shared:              row.Shared,
		VesselOwnerMismatch: row.VesselOwnerMismatch,
		VesselPolicy:        row.VesselPolicy,
		UserPolicy:          row.UserPolicy,
	}, nil
}

// ChatReachesOnly is whether chatID is ownerID's chat on vessel, which nobody else ever drove, and no chat there
// reaches anyone else.
func (s *Store) ChatReachesOnly(ctx context.Context, chatID, vessel, ownerID string) (bool, error) {
	uid, err := db.ParseUUID(ownerID)
	if err != nil {
		return false, err
	}
	only, err := s.q.ChatReachesOnly(ctx, sqlc.ChatReachesOnlyParams{ChatID: chatID, Vessel: vessel, OwnerID: uid})
	if err != nil || only == nil || !*only {
		return false, err
	}
	// Whoever could once drive the vessel, by a share since withdrawn or a relayed turn, may have left something in it.
	st, err := s.VesselSharedPolicyState(ctx, vessel, ownerID)
	return err == nil && !st.Shared, err
}

// UserSharedPolicy reads userID's sparse shared-vessel policy overrides (nil when unset).
func (s *Store) UserSharedPolicy(ctx context.Context, userID string) (map[string]bool, error) {
	uid, err := db.ParseUUID(userID)
	if err != nil {
		return nil, err
	}
	raw, err := s.q.GetUserSharedPolicy(ctx, uid)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return sharedpolicy.DecodeStoredOverrides(raw)
}

// SetUserSharedPolicy replaces userID's sparse shared-vessel overrides (empty stores SQL NULL).
func (s *Store) SetUserSharedPolicy(ctx context.Context, userID string, overrides map[string]bool) error {
	uid, err := db.ParseUUID(userID)
	if err != nil {
		return err
	}
	raw, err := encodeSharedOverrides(overrides)
	if err != nil {
		return err
	}
	return s.q.SetUserSharedPolicy(ctx, sqlc.SetUserSharedPolicyParams{UserID: uid, SharedPolicy: raw})
}

// SetVesselSharedPolicy writes vessel's overrides only when owned by ownerID (or unowned).
// Returns updated=false when the vessel row belongs to another owner.
func (s *Store) SetVesselSharedPolicy(
	ctx context.Context, vessel, ownerID string, overrides map[string]bool,
) (bool, error) {
	uid, err := db.ParseUUID(ownerID)
	if err != nil {
		return false, err
	}
	raw, err := encodeSharedOverrides(overrides)
	if err != nil {
		return false, err
	}
	n, err := s.q.SetVesselSharedPolicy(ctx, sqlc.SetVesselSharedPolicyParams{
		Name: vessel, OwnerID: uid, SharedPolicy: raw,
	})
	return n > 0, err
}

func encodeSharedOverrides(m map[string]bool) ([]byte, error) {
	if len(m) == 0 {
		return nil, nil
	}
	return json.Marshal(m)
}

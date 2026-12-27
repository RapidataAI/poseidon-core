// Package productitems is the gateway's work record in Postgres: the vessels table (a
// vessel's work-state, PRs, place in its tree and the module card it is the work of) and
// its decompositions.
package productitems

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/RapidataAI/poseidon-core/gateway/internal/db"
	"github.com/RapidataAI/poseidon-core/gateway/internal/db/sqlc"
	"github.com/RapidataAI/poseidon-core/gateway/internal/extpoints"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
)

// defaultStatus is the work-state a freshly tracked vessel gets when it carries none: a
// tracked vessel always has a started pod, and a started vessel is always `building`.
const defaultStatus = "building"

// Store is the work record's data-access layer. Construct with New over a live *db.DB.
type Store struct {
	db    *db.DB
	q     *sqlc.Queries
	hooks *extpoints.WorkHooks
}

// New builds a Store over the gateway database. Its work hooks start empty: main registers the board's.
func New(database *db.DB) *Store {
	return &Store{db: database, q: sqlc.New(database.Pool), hooks: extpoints.NewWorkHooks()}
}

// TrackInput is a vessel to track as work. Title and Brief default to the vessel name.
type TrackInput struct {
	VesselName string
	Owner      moduleapi.Person
	Title      string
	Brief      string
	WorkState  string
}

// linkConversation gives a conversation-only session an untracked vessels row, so its PRs
// have a home and every write keyed on the vessel name lands.
func (s *Store) linkConversation(ctx context.Context, in TrackInput) error {
	identityID, err := ownerUUID(in.Owner)
	if err != nil {
		return err
	}
	return s.q.CreateChatVesselLink(ctx, sqlc.CreateChatVesselLinkParams{
		Name:    in.VesselName,
		OwnerID: identityID,
	})
}

// Track makes a vessel tracked work, idempotently on the vessel name, and returns its card
// id. A vessel already tracked keeps its card and state (WorkState seeds a new one only).
// No card (empty id, nil error) for a vessel with no owner, or one a conversation check
// claims, which instead gets an untracked vessels row.
func (s *Store) Track(ctx context.Context, in TrackInput) (string, error) {
	if strings.TrimSpace(in.VesselName) == "" {
		return "", errors.New("productitems: Track requires a vessel name")
	}
	if strings.TrimSpace(in.Owner.ID) == "" {
		return "", nil
	}
	if conversation, err := s.isConversation(ctx, in.VesselName); err != nil {
		return "", err
	} else if conversation {
		return "", s.linkConversation(ctx, in)
	}
	// Cheap pre-check avoids touching users on every already-tracked mirror/board-verb call.
	if existing, err := s.q.GetVesselLink(ctx, in.VesselName); err == nil && existing.CardID.Valid && existing.WorkState != nil {
		return db.FormatUUID(existing.CardID), nil
	} else if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return "", err
	}

	identityID, err := ownerUUID(in.Owner)
	if err != nil {
		return "", err
	}
	status := firstNonEmpty(strings.TrimSpace(in.WorkState), defaultStatus)
	title := firstNonEmpty(in.Title, in.Brief, in.VesselName)
	cardID := pgtype.UUID{Bytes: uuid.New(), Valid: true}

	tx, err := s.db.Pool.Begin(ctx)
	if err != nil {
		return "", err
	}
	defer tx.Rollback(ctx)
	// Serialize concurrent Track calls per vessel so only the caller that transitions the vessel
	// into tracked work fires OriginMirror hooks.
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1, 0))`, "vessel-track:"+in.VesselName); err != nil {
		return "", err
	}
	var existingCard pgtype.UUID
	var existingState *string
	err = tx.QueryRow(ctx, `SELECT card_id, work_state FROM vessels WHERE name = $1 FOR UPDATE`, in.VesselName).
		Scan(&existingCard, &existingState)
	if err == nil && existingCard.Valid && existingState != nil {
		return db.FormatUUID(existingCard), nil
	} else if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return "", err
	}
	qtx := s.q.WithTx(tx)
	if err := qtx.CreateVesselLink(ctx, sqlc.CreateVesselLinkParams{
		Name: in.VesselName, OwnerID: identityID,
		WorkState: &status,
		CardID:    cardID,
	}); err != nil {
		return "", err
	}
	if err := tx.QueryRow(ctx, `SELECT card_id FROM vessels WHERE name = $1`, in.VesselName).Scan(&cardID); err != nil {
		return "", err
	}
	s.runHooks(ctx, tx, moduleapi.WorkEvent{CardID: db.FormatUUID(cardID), Vessel: in.VesselName,
		Origin: moduleapi.OriginMirror, Title: title, Brief: in.Brief, Owner: in.Owner})
	if err := tx.Commit(ctx); err != nil {
		return "", err
	}
	return db.FormatUUID(cardID), nil
}

// ownerUUID is p's users.id as a column value; a person without one owns nothing.
func ownerUUID(p moduleapi.Person) (pgtype.UUID, error) {
	id, err := db.ParseUUID(strings.TrimSpace(p.ID))
	if err != nil {
		return pgtype.UUID{}, fmt.Errorf("productitems: owner %q is no users.id: %w", p.ID, err)
	}
	return id, nil
}

// ChatWork is a vessel's durable record as the chat list reads it: its work-state ("" for a
// conversation), card, whether it is gone, and its PRs, which outlive the pod.
type ChatWork struct {
	Status string
	CardID string
	Gone   bool
	PRs    []PR
}

// Record is w as the board's work record; ok is false for a conversation, which has none.
func (w ChatWork) Record() (WorkRecord, bool) {
	return WorkRecord{CardID: w.CardID, WorkState: w.Status, PRs: w.PRs}, w.Status != ""
}

// ChatWorkByVessels reads names' vessels rows and PRs, keyed by vessel name; a name with no
// vessels row is absent.
func (s *Store) ChatWorkByVessels(ctx context.Context, names []string) (map[string]ChatWork, error) {
	if len(names) == 0 {
		return nil, nil
	}
	return s.vesselWork(ctx, names, false)
}

// SetWorkState writes a tracked vessel's work-state; an empty one is ignored and a
// conversation stays one.
func (s *Store) SetWorkState(ctx context.Context, vesselName, workState string) error {
	ws := strings.TrimSpace(workState)
	if ws == "" {
		return nil
	}
	return s.q.SetVesselWorkState(ctx, sqlc.SetVesselWorkStateParams{Name: vesselName, WorkState: &ws})
}

// StartInput tracks a freshly spawned vessel as a module card's work: CardID's Title and
// Brief are what readers show for it; Owner owns the vessels row.
type StartInput struct {
	CardID, Title, Brief, VesselName, Status string
	Owner                                    moduleapi.Person
}

// StartCard tracks the vessel the caller spawned for a module's card and fires OriginStart,
// in one transaction. Status defaults to the intake state when blank.
func (s *Store) StartCard(ctx context.Context, in StartInput) error {
	cardID, err := db.ParseUUID(strings.TrimSpace(in.CardID))
	if err != nil {
		return err
	}
	if strings.TrimSpace(in.VesselName) == "" {
		return errors.New("productitems: StartCard requires a vessel name")
	}
	st := firstNonEmpty(strings.TrimSpace(in.Status), defaultStatus)
	identityID, err := ownerUUID(in.Owner)
	if err != nil {
		return err
	}
	title := firstNonEmpty(in.Title, in.Brief, in.VesselName)

	tx, err := s.db.Pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if err := s.q.WithTx(tx).CreateVesselLink(ctx, sqlc.CreateVesselLinkParams{
		Name: in.VesselName, OwnerID: identityID, WorkState: &st,
		CardID: cardID,
	}); err != nil {
		return err
	}
	s.runHooks(ctx, tx, moduleapi.WorkEvent{CardID: db.FormatUUID(cardID), Vessel: in.VesselName,
		Origin: moduleapi.OriginStart, Title: title, Brief: in.Brief, Owner: in.Owner})
	return tx.Commit(ctx)
}

// DeletedWork reports what DeleteWork removed: whether the vessel was tracked work, its card,
// and how many chats it archived; both false/zero lets the caller 404 when nothing else existed.
type DeletedWork struct {
	Tracked       bool
	CardID        string
	ArchivedChats int
}

// DeleteWork stops tracking vessel, if it was, and archives every dashboard chat it hosts, in one
// transaction. Both are soft: the transcript and lineage survive. Tearing down the live host
// (Vessel CR + keys) is the web layer's job.
func (s *Store) DeleteWork(ctx context.Context, vesselName string) (DeletedWork, error) {
	vesselName = strings.TrimSpace(vesselName)
	if vesselName == "" {
		return DeletedWork{}, errors.New("productitems: DeleteWork requires a vessel name")
	}
	tx, err := s.db.Pool.Begin(ctx)
	if err != nil {
		return DeletedWork{}, err
	}
	defer tx.Rollback(ctx)

	var out DeletedWork
	var cardID pgtype.UUID
	err = tx.QueryRow(ctx, `UPDATE vessels SET work_state = NULL, work_changed_at = now()
		WHERE name = $1 AND work_state IS NOT NULL RETURNING card_id`, vesselName).Scan(&cardID)
	switch {
	case err == nil:
		out.Tracked, out.CardID = true, db.FormatUUID(cardID)
	case !errors.Is(err, pgx.ErrNoRows):
		return DeletedWork{}, err
	}
	tag, err := tx.Exec(ctx, `
		UPDATE chats SET status = $1
		WHERE status <> $1 AND source = $2 AND (external_key = $3 OR vessel = $3)`,
		db.ChatStatusArchived, db.ChatSourceDashboard, vesselName)
	if err != nil {
		return DeletedWork{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return DeletedWork{}, err
	}
	out.ArchivedChats = int(tag.RowsAffected())
	return out, nil
}

// UntrackVessels stops tracking the given vessels, the board half of the chat front door's
// delete, and returns their cards. It touches no chats: the caller archived exactly the
// ones it means to. Untracked and unknown vessels simply don't match.
func (s *Store) UntrackVessels(ctx context.Context, vesselNames []string) ([]string, error) {
	names := make([]string, 0, len(vesselNames))
	for _, n := range vesselNames {
		if n = strings.TrimSpace(n); n != "" {
			names = append(names, n)
		}
	}
	if len(names) == 0 {
		return nil, nil
	}
	rows, err := s.db.Pool.Query(ctx, `
		UPDATE vessels SET work_state = NULL, work_changed_at = now()
		WHERE name = ANY($1) AND work_state IS NOT NULL
		RETURNING card_id`, names)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id pgtype.UUID
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		if id.Valid {
			ids = append(ids, db.FormatUUID(id))
		}
	}
	return ids, rows.Err()
}

// Untrack makes vessel only a conversation again, leaving its chat and pod: the vessel
// a conversation check claims after it was tracked. Reports whether it was tracked.
func (s *Store) Untrack(ctx context.Context, vesselName string) (bool, error) {
	vesselName = strings.TrimSpace(vesselName)
	if vesselName == "" {
		return false, errors.New("productitems: Untrack requires a vessel name")
	}
	tag, err := s.db.Pool.Exec(ctx, `UPDATE vessels SET work_state = NULL, work_changed_at = now()
		WHERE name = $1 AND work_state IS NOT NULL`, vesselName)
	if err != nil {
		return false, err
	}
	return tag.RowsAffected() > 0, nil
}

// Reassign re-points a vessel's execution identity to toID, upserting a row if absent.
func (s *Store) Reassign(ctx context.Context, vesselName, toID string) error {
	to, err := ownerUUID(moduleapi.Person{ID: toID})
	if err != nil {
		return err
	}
	return s.q.SetVesselOwner(ctx, sqlc.SetVesselOwnerParams{Name: vesselName, OwnerID: to})
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}

// Package packs resolves which packs a vessel boots with and stores the personal settings
// pinned with them.
package packs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"

	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"

	"github.com/jackc/pgx/v5"

	"github.com/RapidataAI/poseidon-core/gateway/internal/db"
	"github.com/RapidataAI/poseidon-core/gateway/internal/db/sqlc"
)

// Settings are the user-owned keys a profile may set. Unknown keys are refused.
type Settings struct {
	OutputStyle        string `json:"outputStyle"`
	NotifyTerminal     bool   `json:"notifyTerminal"`
	DisableAutoCompact bool   `json:"disableAutoCompact"`
	AutoCompactWindow  int32  `json:"autoCompactWindow"`
	ProgressUpdates    bool   `json:"progressUpdates"`
}

// outputStyleName is a style a pack skill declares with `output-style:`; "" is the harness's default.
// A style no pack ships any more is kept: the vessel falls back to the default.
var outputStyleName = regexp.MustCompile(`^[a-z0-9-]{0,40}$`)

// The harness clamps an autoCompactWindow to these bounds.
const (
	minAutoCompactWindow = 100_000
	maxAutoCompactWindow = 1_000_000
)

var userSettingKeys = []string{"outputStyle", "notifyTerminal", "disableAutoCompact", "autoCompactWindow", "progressUpdates"}

func (st Settings) validate() error {
	if !outputStyleName.MatchString(st.OutputStyle) {
		return fmt.Errorf("%w: unknown output style %q", ErrInvalidProfile, st.OutputStyle)
	}
	if w := st.AutoCompactWindow; w != 0 && (w < minAutoCompactWindow || w > maxAutoCompactWindow) {
		return fmt.Errorf("%w: autoCompactWindow %d is outside %d-%d", ErrInvalidProfile, w, minAutoCompactWindow, maxAutoCompactWindow)
	}
	return nil
}

// ErrInvalidProfile wraps a malformed settings write.
var ErrInvalidProfile = errors.New("invalid profile")

// DecodeSettings parses a settings object, refusing keys a user does not own.
func DecodeSettings(raw json.RawMessage) (Settings, error) {
	var keys map[string]json.RawMessage
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &keys); err != nil {
			return Settings{}, fmt.Errorf("%w: settings must be an object", ErrInvalidProfile)
		}
	}
	for k := range keys {
		if !slices.Contains(userSettingKeys, k) {
			return Settings{}, fmt.Errorf("%w: %q is not a user-owned setting", ErrInvalidProfile, k)
		}
	}
	var st Settings
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &st); err != nil {
			return Settings{}, fmt.Errorf("%w: %v", ErrInvalidProfile, err)
		}
	}
	if err := st.validate(); err != nil {
		return Settings{}, err
	}
	return st, nil
}

// Settings reads userID's settings; a person who never saved any gets the zero value.
func (s *Store) Settings(ctx context.Context, userID string) (Settings, error) {
	return settings(ctx, s.q, userID)
}

// SaveSettings replaces userID's settings.
func (s *Store) SaveSettings(ctx context.Context, userID string, st Settings) error {
	if err := st.validate(); err != nil {
		return err
	}
	b, err := json.Marshal(st)
	if err != nil {
		return err
	}
	id, err := db.ParseUUID(userID)
	if err != nil {
		return fmt.Errorf("%w: %q is not a user id", ErrInvalidProfile, userID)
	}
	return s.q.UpsertUserSettings(ctx, sqlc.UpsertUserSettingsParams{UserID: id, Settings: b})
}

// Store reads and writes user_profiles, users.idp_groups and the pack revisions.
type Store struct {
	db *db.DB
	q  *sqlc.Queries
	// ApprovalPaths are the path prefixes an agent's change to which is a proposal (gateway.packs.approvalPaths).
	ApprovalPaths []string
	// GroupsChanged runs after a write to anyone's groups (authz.SubjectCache.Forget); nil runs nothing.
	GroupsChanged func()
	// Permits is core's permission check (authz.Service.Can); nil grants nothing.
	Permits func(ctx context.Context, userID string, p moduleapi.Permission) bool
}

// NewStore builds a Store over the gateway database.
func NewStore(database *db.DB) *Store {
	return &Store{db: database, q: sqlc.New(database.Pool), ApprovalPaths: DefaultApprovalPaths}
}

func (s *Store) groupsChanged() {
	if s.GroupsChanged != nil {
		s.GroupsChanged()
	}
}

// can reports whether userID holds p, through Permits; without Permits nobody does.
func (s *Store) can(ctx context.Context, userID string, p moduleapi.Permission) bool {
	return s.Permits != nil && s.Permits(ctx, userID, p)
}

// SyncIdPGroups stores the identity provider's groups for userID as of now; bindings match them.
func (s *Store) SyncIdPGroups(ctx context.Context, userID string, groups []string) error {
	if groups == nil {
		groups = []string{}
	}
	id, err := db.ParseUUID(userID)
	if err != nil {
		return fmt.Errorf("sync IdP groups: %q is not a user id", userID)
	}
	n, err := s.q.SyncIdPGroups(ctx, sqlc.SyncIdPGroupsParams{ID: id, Groups: groups})
	if err == nil && n == 0 {
		err = fmt.Errorf("sync IdP groups: no users row %s", userID)
	}
	if err == nil {
		s.groupsChanged()
	}
	return err
}

// settings reads an owner's settings with any query interface, so the resolver can run it inside
// its snapshot transaction.
func settings(ctx context.Context, q *sqlc.Queries, userID string) (Settings, error) {
	var st Settings
	id, err := db.ParseUUID(userID)
	if err != nil {
		return st, nil
	}
	raw, err := q.GetUserSettings(ctx, id)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
	case err != nil:
		return Settings{}, err
	default:
		_ = json.Unmarshal(raw, &st)
	}
	return st, nil
}

// UserPack is userID's personal pack, "user/<users.id>"; "" for anything that is not a user id.
func UserPack(userID string) string {
	if id := personID(userID); id != "" {
		return "user/" + id
	}
	return ""
}

// personID is userID in the one spelling pack names use, "" unless it is a users.id.
func personID(userID string) string {
	id, err := db.ParseUUID(userID)
	if err != nil {
		return ""
	}
	return db.FormatUUID(id)
}

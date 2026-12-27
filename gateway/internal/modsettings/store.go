// Package modsettings keeps what people save in Settings › Modules: the rows of module_settings,
// which moduleapi.Setting.Resolve ranks under Helm and over the declared default. docs/design/modules.md#settings
package modsettings

import (
	"context"
	"log/slog"
	"maps"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/RapidataAI/poseidon-core/gateway/internal/db"
	"github.com/RapidataAI/poseidon-core/gateway/internal/db/sqlc"
)

// refreshEvery bounds how long another replica keeps answering with a setting from before a save.
const refreshEvery = 30 * time.Second

// row is one saved setting and who saved it when; By is "" once that person is gone.
type row struct {
	Value string
	By    string
	At    time.Time
}

// Store is module_settings with every row in memory, since modules read their settings per request.
type Store struct {
	q *sqlc.Queries
	// mu orders reads of the table, so one begun before a save never replaces what the save read back.
	mu     sync.Mutex
	values atomic.Pointer[map[string]map[string]string]
}

// NewStore is empty until Refresh.
func NewStore(database *db.DB) *Store { return &Store{q: sqlc.New(database.Pool)} }

// Module is module's saved text by variable, as of the last Refresh. The map is never changed.
func (s *Store) Module(module string) map[string]string {
	if v := s.values.Load(); v != nil {
		return (*v)[module]
	}
	return nil
}

// Refresh reads every row; on an error the last good ones stay.
func (s *Store) Refresh(ctx context.Context) error {
	_, err := s.read(ctx)
	return err
}

func (s *Store) read(ctx context.Context) (map[string]map[string]row, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	saved, err := s.q.ListModuleSettings(ctx)
	if err != nil {
		return nil, err
	}
	rows, values := map[string]map[string]row{}, map[string]map[string]string{}
	for _, r := range saved {
		if rows[r.ModuleID] == nil {
			rows[r.ModuleID], values[r.ModuleID] = map[string]row{}, map[string]string{}
		}
		by := ""
		if r.UpdatedBy != nil {
			by = *r.UpdatedBy
		}
		rows[r.ModuleID][r.Key] = row{Value: r.Value, By: by, At: r.UpdatedAt.Time}
		values[r.ModuleID][r.Key] = r.Value
	}
	s.values.Store(&values)
	return rows, nil
}

// KeepFresh refreshes until ctx ends. Every replica runs it: each serves modules from its own copy.
func (s *Store) KeepFresh(ctx context.Context) {
	t := time.NewTicker(refreshEvery)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		if err := s.Refresh(ctx); err != nil && ctx.Err() == nil {
			slog.ErrorContext(ctx, "module settings: refresh failed; keeping the last ones read", "error", err)
		}
	}
}

// save writes and removes module's rows together and reads them back for this replica.
func (s *Store) save(ctx context.Context, module string, texts map[string]string, removed []string, userID string) error {
	by, err := db.ParseUUID(userID)
	if err != nil {
		return err
	}
	keys := slices.Sorted(maps.Keys(texts))
	values := make([]string, len(keys))
	for i, k := range keys {
		values[i] = texts[k]
	}
	if err := s.q.SaveModuleSettings(ctx, sqlc.SaveModuleSettingsParams{ModuleID: module, Keys: keys, Texts: values,
		Removed: append([]string{}, removed...), UpdatedBy: by}); err != nil {
		return err
	}
	if err := s.Refresh(ctx); err != nil {
		slog.ErrorContext(ctx, "module settings: saved, but reading them back failed; the next refresh applies them", "error", err)
	}
	return nil
}

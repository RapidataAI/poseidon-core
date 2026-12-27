// Package testdb opens a test database the way the gateway's boot leaves it: core
// migrations, then each module's schema, then the search path. It sits outside
// gateway/internal so module tests (through pkg/moduleapi/moduletest) can use it.
package testdb

import (
	"context"
	"log/slog"
	"slices"
	"strings"
	"sync"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/RapidataAI/poseidon-core/gateway/internal/db"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
)

// EnvDatabaseURL names the test database every DB-backed test opens.
const EnvDatabaseURL = "POSEIDON_TEST_DATABASE_URL"

var (
	sharedMu    sync.Mutex
	sharedPools = map[string]*pgxpool.Pool{}
)

// Open migrates the database at url (core, then mods in order) and returns a pool on
// it. The caller closes the pool.
func Open(ctx context.Context, url string, mods ...moduleapi.Manifest) (*pgxpool.Pool, error) {
	d, err := db.Open(ctx, db.Config{URL: url, AutoMigrate: true}, slog.Default())
	if err != nil {
		return nil, err
	}
	schemas := make([]string, 0, len(mods))
	for _, m := range mods {
		if m.Migrations == nil {
			continue
		}
		if err := d.MigrateSchema(ctx, m.Schema(), m.Migrations); err != nil {
			d.Close()
			return nil, err
		}
		schemas = append(schemas, m.Schema())
	}
	if len(schemas) > 0 {
		if err := d.SetModuleSearchPath(ctx, schemas); err != nil {
			d.Close()
			return nil, err
		}
	}
	return d.Pool, nil
}

// SharedPool migrates url for core and mods once per (url, schema set) and returns a
// memoized pool. Callers must not close the returned pool.
func SharedPool(url string, mods ...moduleapi.Manifest) (*pgxpool.Pool, error) {
	key := poolKey(url, mods)
	sharedMu.Lock()
	defer sharedMu.Unlock()
	if p, ok := sharedPools[key]; ok {
		return p, nil
	}
	p, err := Open(context.Background(), url, mods...)
	if err != nil {
		return nil, err
	}
	sharedPools[key] = p
	return p, nil
}

// Invalidate evicts cached pools for url without closing them, so an active caller that
// resets schemas keeps its pool while later tests open a fresh migrated pool.
func Invalidate(url string) {
	if url == "" {
		return
	}
	prefix := url + "\x00"
	sharedMu.Lock()
	defer sharedMu.Unlock()
	for k := range sharedPools {
		if strings.HasPrefix(k, prefix) {
			delete(sharedPools, k)
		}
	}
}

func poolKey(url string, mods []moduleapi.Manifest) string {
	var schemas []string
	for _, m := range mods {
		if m.Migrations != nil {
			schemas = append(schemas, m.Schema())
		}
	}
	slices.Sort(schemas)
	schemas = slices.Compact(schemas)
	return url + "\x00" + strings.Join(schemas, ",")
}

// Package dbtest hands gateway tests a core-migrated *db.DB on the shared test database.
package dbtest

import (
	"os"
	"testing"

	"github.com/RapidataAI/poseidon-core/gateway/internal/db"
	"github.com/RapidataAI/poseidon-core/gateway/testdb"
)

// OpenDB returns a core-migrated *db.DB for testdb.EnvDatabaseURL, skipping t when it is unset.
// Its pool is shared per URL for the test binary; callers must not close it.
func OpenDB(t testing.TB) *db.DB {
	t.Helper()
	url := os.Getenv(testdb.EnvDatabaseURL)
	if url == "" {
		t.Skip(testdb.EnvDatabaseURL + " not set; skipping live-DB integration test")
	}
	// Fail fast if a DB test opts into t.Parallel(): tests in one package share this database.
	t.Setenv(testdb.EnvDatabaseURL, url)
	pool, err := testdb.SharedPool(url)
	if err != nil {
		t.Fatalf("open test database: %v", err)
	}
	return db.Wrap(pool, url)
}

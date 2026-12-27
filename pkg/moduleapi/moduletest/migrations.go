package moduletest

import (
	"context"
	"os"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/RapidataAI/poseidon-core/gateway/testdb"
)

// DropSchema drops a module's schema so the next Migrate builds it on a fresh database.
func DropSchema(t testing.TB, pool *pgxpool.Pool, schema string) {
	t.Helper()
	q := "DROP SCHEMA IF EXISTS " + pgx.Identifier{schema}.Sanitize() + " CASCADE"
	if _, err := pool.Exec(context.Background(), q); err != nil {
		t.Fatalf("%s: %v", q, err)
	}
	// Evict memoized pools without closing active borrowers so later tests re-run migrations.
	testdb.Invalidate(os.Getenv(DatabaseURLEnv))
	if cfg := pool.Config(); cfg != nil {
		testdb.Invalidate(cfg.ConnString())
	}
}

// Count runs q, which selects one integer, and returns it.
func Count(t testing.TB, pool *pgxpool.Pool, q string, args ...any) int {
	t.Helper()
	var n int
	if err := pool.QueryRow(context.Background(), q, args...).Scan(&n); err != nil {
		t.Fatalf("%s: %v", q, err)
	}
	return n
}

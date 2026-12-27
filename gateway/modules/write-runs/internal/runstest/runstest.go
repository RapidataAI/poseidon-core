package runstest

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
)

type schemaOnly struct{}

func (schemaOnly) Manifest() moduleapi.Manifest {
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		panic("runstest: cannot resolve migrations path")
	}
	return moduleapi.Manifest{
		ID:         "write-runs",
		Title:      "Write runs",
		Owners:     []string{"@octocat"},
		Migrations: os.DirFS(filepath.Join(filepath.Dir(file), "..", "..", "migrations")),
	}
}

func (schemaOnly) Provision(context.Context, moduleapi.Host) error { return nil }

// SchemaModule exposes the write-runs migration schema without wiring the full module.
func SchemaModule() moduleapi.Module { return schemaOnly{} }

// ResetTables clears write-runs rows between tests on a shared database pool.
func ResetTables(t testing.TB, pool *pgxpool.Pool) {
	t.Helper()
	ctx := context.Background()
	for _, q := range []string{"DELETE FROM write_runs.agent_run_events", "DELETE FROM write_runs.agent_runs"} {
		if _, err := pool.Exec(ctx, q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
}

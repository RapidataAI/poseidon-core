package writeruns

import (
	"context"
	"testing"

	"github.com/RapidataAI/poseidon-core/gateway/modules/write-runs/runs"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi/moduletest"
)

// Skipped unless POSEIDON_TEST_DATABASE_URL is set.
func TestMigrationCreatesTheTablesOnAFreshDatabase(t *testing.T) {
	pool := moduletest.Database(t)
	moduletest.DropSchema(t, pool, "write_runs")
	moduletest.Migrate(t, New())
	for _, table := range []string{"agent_runs", "agent_run_events"} {
		if n := moduletest.Count(t, pool, `SELECT count(*) FROM pg_tables WHERE schemaname = 'write_runs' AND tablename = $1`, table); n != 1 {
			t.Fatalf("write_runs.%s missing after a fresh migration", table)
		}
	}
	refs := []runs.Ref{{Name: runs.CapNoop}}
	run, err := runs.New(pool).Propose(context.Background(), runs.Proposal{VesselName: "session-fresh", Intent: "x",
		BlastRadius: "y", Script: "#!/usr/bin/env bash\nset -euo pipefail\n", Capabilities: refs})
	if err != nil || run.Status != "proposed" {
		t.Fatalf("propose on fresh tables = %+v, %v", run, err)
	}
}

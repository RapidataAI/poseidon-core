package mcp

import (
	"context"
	"testing"

	"github.com/RapidataAI/poseidon-core/gateway/modules/mcp/mcpchanges"
	"github.com/RapidataAI/poseidon-core/gateway/modules/mcp/mcpgrant"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi/moduletest"
)

// Skipped unless POSEIDON_TEST_DATABASE_URL is set.
func TestMigrationCreatesTheTablesOnAFreshDatabase(t *testing.T) {
	ctx := context.Background()
	pool := moduletest.Database(t)
	moduletest.DropSchema(t, pool, "mcp")
	moduletest.Migrate(t, New())
	for _, table := range []string{"oauth_clients", "mcp_change_sets", "mcp_change_calls"} {
		if n := moduletest.Count(t, pool, `SELECT count(*) FROM pg_tables WHERE schemaname = 'mcp' AND tablename = $1`, table); n != 1 {
			t.Fatalf("mcp.%s missing after a fresh migration", table)
		}
	}
	if n := moduletest.Count(t, pool, `SELECT count(*) FROM pg_indexes WHERE schemaname = 'mcp' AND indexname LIKE 'mcp_change_sets_%_idx'`); n != 3 {
		t.Fatalf("%d change-set indexes on a fresh database, want 3", n)
	}
	store := mcpchanges.New(pool)
	in := mcpchanges.Hold{VesselName: "session-f", OwnerID: "fresh@example.com", ServerID: "drive", MCPURL: "https://drive/mcp",
		Tool: "t", Arguments: "{}"}
	first, _, _, err := store.Hold(ctx, in)
	if err != nil {
		t.Fatalf("hold on a fresh table: %v", err)
	}
	again, seq, _, err := store.Hold(ctx, in)
	if err != nil || again.ID != first.ID || seq != 2 {
		t.Fatalf("the one-pending-set index is missing: %+v %d %v", again, seq, err)
	}
	if err := (mcpgrant.DBClients{DB: pool}).Put(ctx, "https://as", "https://cb", "mcp openid", "c"); err != nil {
		t.Fatal(err)
	}
}

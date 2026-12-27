package productitems

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"

	"github.com/RapidataAI/poseidon-core/gateway/internal/db"
	"github.com/RapidataAI/poseidon-core/gateway/internal/db/dbtest"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
	"github.com/RapidataAI/poseidon-core/pkg/obs"
)

func openHooksDB(t *testing.T) *db.DB {
	t.Helper()
	database := dbtest.OpenDB(t)
	return database
}

func readBrief(t *testing.T, s *Store, id string) string {
	t.Helper()
	var brief string
	if err := s.db.Pool.QueryRow(context.Background(), `SELECT coalesce(spawn_error, '') FROM vessels WHERE card_id = $1`, id).Scan(&brief); err != nil {
		t.Fatalf("read item %s: %v", id, err)
	}
	return brief
}

func hookErrors(t *testing.T, reader *sdkmetric.ManualReader) map[string]int64 {
	t.Helper()
	var rm metricdata.ResourceMetrics
	if err := reader.Collect(context.Background(), &rm); err != nil {
		t.Fatal(err)
	}
	out := map[string]int64{}
	for _, sm := range rm.ScopeMetrics {
		for _, m := range sm.Metrics {
			if m.Name != obs.MetricModuleHookDuration {
				continue
			}
			for _, dp := range m.Data.(metricdata.Histogram[float64]).DataPoints {
				if outcome, _ := dp.Attributes.Value("outcome"); outcome.AsString() != obs.HookError {
					continue
				}
				mod, _ := dp.Attributes.Value("module")
				point, _ := dp.Attributes.Value("point")
				out[mod.AsString()+"/"+point.AsString()] += int64(dp.Count)
			}
		}
	}
	return out
}

// A failing, panicking or slow hook rolls back only itself: the write commits, later hooks
// run in order, statement_timeout is restored, and each failure is counted.
func TestWorkHooksIsolateFailuresIntegration(t *testing.T) {
	database := openHooksDB(t)
	ctx := context.Background()
	s := New(database)
	reader := sdkmetric.NewManualReader()
	metrics, err := obs.NewGatewayMetrics(sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader)))
	if err != nil {
		t.Fatal(err)
	}
	s.WorkHooks().SetMetrics(metrics)

	var order []string
	var timeouts []string
	write := func(name, brief string, fail func() error) moduleapi.WorkHook {
		return func(ctx context.Context, tx pgx.Tx, ev moduleapi.WorkEvent) error {
			order = append(order, name)
			var visible bool
			if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM vessels WHERE card_id = $1)`, ev.CardID).Scan(&visible); err != nil || !visible {
				t.Errorf("hook %s cannot see the uncommitted vessel: %v", name, err)
			}
			if _, err := tx.Exec(ctx, `UPDATE vessels SET spawn_error = $2 WHERE card_id = $1`, ev.CardID, brief); err != nil {
				return err
			}
			return fail()
		}
	}
	s.WorkHooks().Add("broken", write("broken", "from broken", func() error { return errors.New("boom") }))
	s.WorkHooks().Add("panicky", write("panicky", "from panicky", func() error { panic("hook panicked") }))
	s.WorkHooks().Add("slow", func(ctx context.Context, tx pgx.Tx, ev moduleapi.WorkEvent) error {
		order = append(order, "slow")
		_, err := tx.Exec(ctx, `SELECT pg_sleep(3)`)
		return err
	})
	s.WorkHooks().Add("good", write("good", "from good", func() error { return nil }))
	s.WorkHooks().Add("probe", func(ctx context.Context, tx pgx.Tx, _ moduleapi.WorkEvent) error {
		order = append(order, "probe")
		var v string
		err := tx.QueryRow(ctx, `SELECT current_setting('statement_timeout')`).Scan(&v)
		timeouts = append(timeouts, v)
		return err
	})

	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `SET LOCAL statement_timeout = '45s'`); err != nil {
		t.Fatal(err)
	}
	id, err := s.TrackSpawnedTx(ctx, tx, SpawnedWork{
		Title: "hooked", Brief: "core brief", OwnerID: mustUser(t, s, "hooks@example.com"), VesselName: "session-hooks-iso",
	})
	if err != nil {
		t.Fatalf("TrackSpawnedTx: %v", err)
	}
	var after string
	if err := tx.QueryRow(ctx, `SELECT current_setting('statement_timeout')`).Scan(&after); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("the core write must commit despite failing hooks: %v", err)
	}

	if want := []string{"broken", "panicky", "slow", "good", "probe"}; !slices.Equal(order, want) {
		t.Fatalf("hooks ran %v, want %v", order, want)
	}
	if got := readBrief(t, s, db.FormatUUID(id)); got != "from good" {
		t.Fatalf("brief = %q, want only the good hook's write", got)
	}
	if after != "45s" || len(timeouts) != 1 || timeouts[0] != "2s" {
		t.Fatalf("statement_timeout in a hook / after the hooks = %v / %q, want 2s / 45s", timeouts, after)
	}
	errs := hookErrors(t, reader)
	for _, k := range []string{"broken/spawn", "panicky/spawn", "slow/spawn"} {
		if errs[k] != 1 {
			t.Fatalf("hook errors = %v, want one each for broken, panicky and slow", errs)
		}
	}
	if errs["good/spawn"] != 0 {
		t.Fatalf("a hook that succeeded was counted: %v", errs)
	}
}

func mustUser(t *testing.T, s *Store, email string) pgtype.UUID {
	t.Helper()
	id, err := s.ensureUser(context.Background(), email, "")
	if err != nil {
		t.Fatal(err)
	}
	return id
}

package db

import (
	"context"
	"fmt"
	"maps"
	"strings"
	"testing"
	"testing/fstest"

	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"

	"github.com/RapidataAI/poseidon-core/pkg/obs"
)

func aheadMetrics(t *testing.T) (*obs.GatewayMetrics, func() map[string]int64) {
	t.Helper()
	reader := sdkmetric.NewManualReader()
	m, err := obs.NewGatewayMetrics(sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader)))
	if err != nil {
		t.Fatal(err)
	}
	return m, func() map[string]int64 {
		var rm metricdata.ResourceMetrics
		if err := reader.Collect(context.Background(), &rm); err != nil {
			t.Fatal(err)
		}
		counts := map[string]int64{}
		for _, scope := range rm.ScopeMetrics {
			for _, metric := range scope.Metrics {
				sum, ok := metric.Data.(metricdata.Sum[int64])
				if metric.Name != obs.MetricDBMigrationsAhead || !ok {
					continue
				}
				for _, dp := range sum.DataPoints {
					stream, _ := dp.Attributes.Value("stream")
					counts[stream.AsString()] += dp.Value
				}
			}
		}
		return counts
	}
}

// A build boots on a database a reverted PR migrated past it: golang-migrate alone refuses a
// version it has no file for. A dirty one ahead still fails, and so does one short of the baseline.
func TestOpenByMigrationVersion(t *testing.T) {
	d, raw := openModuleTestDB(t)
	ctx := context.Background()
	var version int64
	if err := d.Pool.QueryRow(ctx, `SELECT version FROM schema_migrations`).Scan(&version); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = d.Pool.Exec(context.Background(), `UPDATE schema_migrations SET version = $1, dirty = false`, version)
	})
	for _, tc := range []struct {
		name    string
		version int64
		dirty   bool
		wantErr string
	}{
		{name: "one version ahead boots", version: version + 1},
		{name: "dirty and ahead fails", version: version + 1, dirty: true, wantErr: "dirty"},
		{name: "short of the baseline is refused", version: 149, wantErr: "upgrade through poseidon-core " + lastHistoryRelease},
	} {
		t.Run(tc.name, func(t *testing.T) {
			exec(t, d, fmt.Sprintf(`UPDATE schema_migrations SET version = %d, dirty = %t`, tc.version, tc.dirty))
			metrics, counts := aheadMetrics(t)
			got, err := Open(ctx, Config{URL: raw, AutoMigrate: true, Metrics: metrics}, nil)
			if err == nil {
				got.Close()
			}
			if tc.wantErr == "" {
				state, herr := d.Health(ctx)
				if err != nil || herr != nil || int64(state.Version) != tc.version || state.Dirty || counts()["core"] != 1 {
					t.Fatalf("Open = %v; health = %+v, %v; want version %d left alone and counted ahead once", err, state, herr, tc.version)
				}
			} else if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("Open = %v, want an error containing %q", err, tc.wantErr)
			}
		})
	}
}

// A database whose attachments still hold bytes is refused: this build serves them from the blob store alone.
func TestOpenRefusesUnmovedAttachmentBytes(t *testing.T) {
	d, raw := openModuleTestDB(t)
	ctx := context.Background()
	exec(t, d, `INSERT INTO users (email, display_name) VALUES ('unmoved@example.com', 'Unmoved') ON CONFLICT DO NOTHING`)
	t.Cleanup(func() {
		_, _ = d.Pool.Exec(context.Background(), `DELETE FROM users WHERE email = 'unmoved@example.com'`)
	})
	for _, tc := range []struct{ data, wantErr string }{
		{`'\x01'`, "run poseidon-core " + lastAttachmentMover},
		{`NULL`, ""},
	} {
		exec(t, d, `DELETE FROM message_attachments WHERE author_id = (SELECT id FROM users WHERE email = 'unmoved@example.com')`)
		exec(t, d, `INSERT INTO message_attachments (author_id, mime, data) SELECT id, 'image/png', `+tc.data+` FROM users WHERE email = 'unmoved@example.com'`)
		got, err := Open(ctx, Config{URL: raw, AutoMigrate: true}, nil)
		if err == nil {
			got.Close()
		}
		if (tc.wantErr == "") != (err == nil) || (err != nil && !strings.Contains(err.Error(), tc.wantErr)) {
			t.Fatalf("Open with data %s = %v, want %q", tc.data, err, tc.wantErr)
		}
	}
}

// A module stream a newer image migrated keeps working; dirty and ahead still fails.
func TestMigrateSchemaToleratesAStreamAheadOfTheBuild(t *testing.T) {
	d, _ := openModuleTestDB(t)
	ctx := context.Background()
	exec(t, d, `DROP SCHEMA IF EXISTS ahead_mod CASCADE`)
	one := fstest.MapFS{
		"000001_a.up.sql":   {Data: []byte(`CREATE TABLE IF NOT EXISTS a (id int);`)},
		"000001_a.down.sql": {Data: []byte(`SELECT 1;`)},
	}
	two := fstest.MapFS{
		"000002_b.up.sql":   {Data: []byte(`CREATE TABLE IF NOT EXISTS b (id int);`)},
		"000002_b.down.sql": {Data: []byte(`SELECT 1;`)},
	}
	maps.Copy(two, one)
	if err := d.MigrateSchema(ctx, "ahead_mod", two); err != nil {
		t.Fatal(err)
	}

	metrics, counts := aheadMetrics(t)
	prev := &DB{Pool: d.Pool, url: d.url, metrics: metrics}
	if err := prev.MigrateSchema(ctx, "ahead_mod", one); err != nil {
		t.Fatalf("MigrateSchema with files 1..1 on a stream at 2 = %v, want nil", err)
	}
	if state, err := d.SchemaHealth(ctx, "ahead_mod"); err != nil || state.Version != 2 || state.Dirty {
		t.Fatalf("health = %+v, %v; want version 2 left alone", state, err)
	}
	if got := counts(); got["ahead_mod"] != 1 {
		t.Fatalf("%s = %v, want ahead_mod counted once", obs.MetricDBMigrationsAhead, got)
	}

	exec(t, d, `UPDATE ahead_mod.schema_migrations SET dirty = true`)
	if err := prev.MigrateSchema(ctx, "ahead_mod", one); err == nil {
		t.Fatal("MigrateSchema on a dirty stream ahead of the build = nil, want an error")
	}
}

// What only the history before a baseline can finish is refused before anything runs, so
// schema_migrations stays as it was; a baseline that failed by itself re-runs.
func TestMigrateSchemaRefusesAStreamBeforeItsBaseline(t *testing.T) {
	d, _ := openModuleTestDB(t)
	ctx := context.Background()
	baseline := fstest.MapFS{"000002_baseline.up.sql": {Data: []byte(`CREATE TABLE IF NOT EXISTS base_mod_t (id int);`)}}
	for _, tc := range []struct {
		name, setup, wantErr, wantState string
	}{
		{name: "stream short of its baseline", wantErr: "enable the base-mod module", wantState: "1 false",
			setup: `CREATE SCHEMA base_mod; CREATE TABLE base_mod.schema_migrations (version bigint PRIMARY KEY, dirty boolean NOT NULL);
				INSERT INTO base_mod.schema_migrations VALUES (1, false)`},
		{name: "dirty at the baseline with older tables in place", wantErr: "is dirty from a release before the baseline", wantState: "2 true",
			setup: `CREATE SCHEMA base_mod; CREATE TABLE base_mod.schema_migrations (version bigint PRIMARY KEY, dirty boolean NOT NULL);
				INSERT INTO base_mod.schema_migrations VALUES (2, true); CREATE TABLE base_mod.base_mod_t (id int)`},
		{name: "dirty at the baseline with its older table still in public", wantErr: "is dirty from a release before the baseline", wantState: "2 true",
			setup: `CREATE SCHEMA base_mod; CREATE TABLE base_mod.schema_migrations (version bigint PRIMARY KEY, dirty boolean NOT NULL);
				INSERT INTO base_mod.schema_migrations VALUES (2, true); CREATE TABLE public.base_mod_t (id int)`},
		{name: "a baseline that failed on its own re-runs", wantState: "2 false",
			setup: `CREATE SCHEMA base_mod; CREATE TABLE base_mod.schema_migrations (version bigint PRIMARY KEY, dirty boolean NOT NULL);
				INSERT INTO base_mod.schema_migrations VALUES (2, true)`},
		{name: "baseline table still in public", wantErr: "public.base_mod_t predates the base_mod baseline", wantState: "",
			setup: `CREATE TABLE public.base_mod_t (id int)`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			exec(t, d, `DROP SCHEMA IF EXISTS base_mod CASCADE; DROP TABLE IF EXISTS public.base_mod_t`)
			t.Cleanup(func() {
				_, _ = d.Pool.Exec(context.Background(), `DROP SCHEMA IF EXISTS base_mod CASCADE; DROP TABLE IF EXISTS public.base_mod_t`)
			})
			exec(t, d, tc.setup)
			err := d.MigrateCoreSchema(ctx, "base_mod", baseline)
			if tc.wantErr == "" && err != nil || tc.wantErr != "" && (err == nil || !strings.Contains(err.Error(), tc.wantErr)) {
				t.Fatalf("MigrateSchema = %v, want an error containing %q", err, tc.wantErr)
			}
			var state string
			_ = d.Pool.QueryRow(ctx, `SELECT coalesce(string_agg(version || ' ' || dirty, ','), '') FROM base_mod.schema_migrations`).Scan(&state)
			if state != tc.wantState {
				t.Fatalf("base_mod.schema_migrations = %q, want %q", state, tc.wantState)
			}
		})
	}
	t.Run("a module core does not ship keeps its public tables to itself", func(t *testing.T) {
		exec(t, d, `DROP SCHEMA IF EXISTS base_mod CASCADE; DROP TABLE IF EXISTS public.base_mod_t; CREATE TABLE public.base_mod_t (id int)`)
		t.Cleanup(func() {
			_, _ = d.Pool.Exec(context.Background(), `DROP SCHEMA IF EXISTS base_mod CASCADE; DROP TABLE IF EXISTS public.base_mod_t`)
		})
		if err := d.MigrateSchema(ctx, "base_mod", baseline); err != nil {
			t.Fatalf("MigrateSchema = %v, want the baseline applied", err)
		}
	})
}

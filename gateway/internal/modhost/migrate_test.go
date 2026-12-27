package modhost

import (
	"context"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/RapidataAI/poseidon-core/pkg/moduleapi/moduletest"

	"github.com/RapidataAI/poseidon-core/gateway/internal/db"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
)

func migrations(up string) fstest.MapFS {
	return fstest.MapFS{
		"000001_init.up.sql":   {Data: []byte(up)},
		"000001_init.down.sql": {Data: []byte("SELECT 1;")},
	}
}

// Each enabled module's stream lands in its own schema and bookkeeping table; a
// failing one is marked failed without stopping the rest. Skipped unless
// POSEIDON_TEST_DATABASE_URL is set.
func TestMigrateAppliesEachModuleToItsOwnSchema(t *testing.T) {
	raw := os.Getenv("POSEIDON_TEST_DATABASE_URL")
	if raw == "" {
		t.Skip("POSEIDON_TEST_DATABASE_URL not set; skipping live-DB integration test")
	}
	ctx := context.Background()
	database, err := db.Open(ctx, db.Config{URL: raw, AutoMigrate: true}, slog.Default())
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	if _, err := database.Pool.Exec(ctx, `DROP SCHEMA IF EXISTS mod_ok, mod_bad, mod_off CASCADE`); err != nil {
		t.Fatal(err)
	}
	withMigrations := func(id, up string) moduleapi.Module {
		m := manifest(id, dash("/api/"+id))
		m.Migrations = migrations(up)
		return fakeModule{man: m}
	}
	mods := []moduleapi.Module{
		withMigrations("mod-ok", `CREATE TABLE mod_ok.things (id int PRIMARY KEY); INSERT INTO mod_ok.things VALUES (1);
			CREATE TABLE unqualified (id int);`),
		withMigrations("mod-bad", `SELECT no_such_function();`),
		withMigrations("mod-off", `CREATE TABLE mod_off.things (id int);`),
	}
	for run := 1; run <= 2; run++ {
		h, err := newListed(Config{Modules: mods, Getenv: env(map[string]string{unlisted: "mod-off"}), Log: quiet, DB: database})
		if err != nil {
			t.Fatal(err)
		}
		h.Migrate(ctx)
		if got := h.SearchPathState(); got != "ok" {
			t.Fatalf("run %d: search_path state = %q", run, got)
		}
		h.Provision(ctx, Services{Authz: moduletest.AllowAll{}})
		if got := h.byID["mod-ok"].status(); got != StatusOK {
			t.Fatalf("run %d: mod-ok = %s", run, got)
		}
		if got := h.byID["mod-bad"].status(); got != StatusFailed {
			t.Fatalf("run %d: mod-bad = %s", run, got)
		}
		if s := h.MigrationStates(ctx)["mod-bad"]; s.Error != "migrate failed; see the gateway logs" {
			t.Fatalf("run %d: health mod-bad error = %q, want the SQL error kept out of /health", run, s.Error)
		}
		mux := http.NewServeMux()
		pass := func(next http.Handler) http.Handler { return next }
		h.Mount(mux, Surfaces{Dashboard: pass, Agent: pass})
		if w := serve(mux, "GET", "/api/mod-bad", nil); w.Code != http.StatusServiceUnavailable {
			t.Fatalf("failed module = %d", w.Code)
		}
	}

	var rows, version int
	if err := database.Pool.QueryRow(ctx, `SELECT count(*) FROM mod_ok.things`).Scan(&rows); err != nil || rows != 1 {
		t.Fatalf("mod_ok.things = %d rows, %v; want the migration applied once", rows, err)
	}
	if err := database.Pool.QueryRow(ctx, `SELECT version FROM mod_ok.schema_migrations`).Scan(&version); err != nil || version != 1 {
		t.Fatalf("mod_ok.schema_migrations = %d, %v", version, err)
	}
	var inModule, inPublic *string
	_ = database.Pool.QueryRow(ctx, `SELECT to_regclass('mod_ok.unqualified')::text, to_regclass('public.unqualified')::text`).
		Scan(&inModule, &inPublic)
	if inModule == nil || inPublic != nil {
		t.Fatal("an unqualified CREATE TABLE in a module migration must land in the module's schema, not public")
	}
	h, err := newListed(Config{Modules: mods, Log: quiet, DB: database})
	if err != nil {
		t.Fatal(err)
	}
	states := h.MigrationStates(ctx)
	if s := states["mod-ok"]; s.Version != 1 || s.Dirty || s.Error != "" {
		t.Errorf("health mod-ok = %+v", s)
	}
	if s := states["mod-bad"]; !s.Dirty && s.Error == "" {
		t.Errorf("health mod-bad = %+v, want it dirty", s)
	}
	var offSchema *string
	_ = database.Pool.QueryRow(ctx, `SELECT to_regnamespace('mod_off')::text`).Scan(&offSchema)
	if offSchema != nil {
		t.Fatal("a disabled module's migrations ran")
	}
	var setting string
	err = database.Pool.QueryRow(ctx, `SELECT array_to_string(s.setconfig, ';') FROM pg_db_role_setting s
		JOIN pg_database d ON d.oid = s.setdatabase JOIN pg_roles r ON r.oid = s.setrole
		WHERE d.datname = current_database() AND r.rolname = current_user`).Scan(&setting)
	if err != nil || !strings.Contains(setting, `search_path="$user", public, mod_bad, mod_off, mod_ok`) {
		t.Fatalf("role setting = %q, %v; want every compiled-in module schema after public", setting, err)
	}
}

// A gateway role without CREATE on its database migrates a module whose schema a DBA
// created for it. Skipped unless POSEIDON_TEST_DATABASE_URL is set.
func TestMigrateNeedsNoDatabaseCreateWhenTheSchemaExists(t *testing.T) {
	raw := os.Getenv("POSEIDON_TEST_DATABASE_URL")
	if raw == "" {
		t.Skip("POSEIDON_TEST_DATABASE_URL not set; skipping live-DB integration test")
	}
	ctx := context.Background()
	admin, err := db.Open(ctx, db.Config{URL: raw, AutoMigrate: true}, slog.Default())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(admin.Close)
	var role string // roles are server-wide: one per database keeps runs on other databases apart
	if err := admin.Pool.QueryRow(ctx, `SELECT left('modhost_no_create_' || regexp_replace(lower(current_database()), '\W', '_', 'g'), 63)`).
		Scan(&role); err != nil {
		t.Fatal(err)
	}
	reset := []string{
		`DROP SCHEMA IF EXISTS mod_dba CASCADE`,
		`DO $$ BEGIN IF EXISTS (SELECT FROM pg_roles WHERE rolname = '` + role + `') THEN
			EXECUTE 'DROP OWNED BY ` + role + `'; EXECUTE 'DROP ROLE ` + role + `'; END IF; END $$`,
	}
	for _, q := range append(reset, `CREATE ROLE `+role+` LOGIN PASSWORD 'pw'`,
		`CREATE SCHEMA mod_dba AUTHORIZATION `+role) {
		if _, err := admin.Pool.Exec(ctx, q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	t.Cleanup(func() {
		for _, q := range reset {
			if _, err := admin.Pool.Exec(context.Background(), q); err != nil {
				t.Errorf("%s: %v", q, err)
			}
		}
	})
	u, err := url.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	u.User = url.UserPassword(role, "pw")
	gateway, err := db.Open(ctx, db.Config{URL: u.String()}, slog.Default())
	if err != nil {
		t.Fatal(err)
	}
	defer gateway.Close()
	var canCreate bool
	if err := gateway.Pool.QueryRow(ctx, `SELECT has_database_privilege(current_user, current_database(), 'CREATE')`).
		Scan(&canCreate); err != nil || canCreate {
		t.Fatalf("the test role must lack database CREATE: %v, %v", canCreate, err)
	}

	m := manifest("mod-dba", dash("/api/mod-dba"))
	m.Migrations = migrations(`CREATE TABLE mod_dba.things (id int);`)
	h, err := newListed(Config{Modules: []moduleapi.Module{fakeModule{man: m}}, Log: quiet, DB: gateway})
	if err != nil {
		t.Fatal(err)
	}
	h.Migrate(ctx)
	if got := h.byID["mod-dba"].status(); got != StatusOK {
		t.Fatalf("mod-dba = %s, want it migrated into the schema it was given", got)
	}
}

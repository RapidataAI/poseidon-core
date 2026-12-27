package db

import (
	"context"
	"net/url"
	"os"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"testing/fstest"
	"time"

	"github.com/jackc/pgx/v5"
)

func TestSearchPathEntries(t *testing.T) {
	for in, want := range map[string][]string{
		`"$user", public`:           {`"$user"`, "public"},
		`public,extensions , "a,b"`: {"public", "extensions", `"a,b"`},
		`"Mixed""Case", notes`:      {`"Mixed""Case"`, "notes"},
		``:                          nil,
	} {
		if got := searchPathEntries(in); !slices.Equal(got, want) {
			t.Errorf("searchPathEntries(%q) = %q, want %q", in, got, want)
		}
	}
	if got := normalized([]string{`"$user"`, "Public", `"Mixed""Case"`}); !slices.Equal(got, []string{"$user", "public", `Mixed"Case`}) {
		t.Errorf("normalized = %q", got)
	}
}

// openModuleTestDB is the test database with core migrations applied. Skipped unless
// POSEIDON_TEST_DATABASE_URL is set.
func openModuleTestDB(t *testing.T) (*DB, string) {
	t.Helper()
	raw := os.Getenv("POSEIDON_TEST_DATABASE_URL")
	if raw == "" {
		t.Skip("POSEIDON_TEST_DATABASE_URL not set; skipping live-DB integration test")
	}
	d, err := Open(context.Background(), Config{URL: raw, AutoMigrate: true}, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(d.Close)
	return d, raw
}

func exec(t *testing.T, d *DB, sql string) {
	t.Helper()
	if _, err := d.Pool.Exec(context.Background(), sql); err != nil {
		t.Fatalf("%s: %v", sql, err)
	}
}

func roleSearchPath(t *testing.T, d *DB) string {
	t.Helper()
	var setting string
	err := d.Pool.QueryRow(context.Background(), `SELECT coalesce(array_to_string(s.setconfig, ';'), '')
		FROM pg_db_role_setting s JOIN pg_database d ON d.oid = s.setdatabase JOIN pg_roles r ON r.oid = s.setrole
		WHERE d.datname = current_database() AND r.rolname = current_user`).Scan(&setting)
	if err != nil {
		t.Fatal(err)
	}
	return setting
}

// The role's search_path keeps what an operator put there; the module schemas are added
// once, however often the gateway boots.
func TestSetModuleSearchPathKeepsTheExistingSetting(t *testing.T) {
	d, raw := openModuleTestDB(t)
	ctx := context.Background()
	var role, database string
	if err := d.Pool.QueryRow(ctx, `SELECT current_user, current_database()`).Scan(&role, &database); err != nil {
		t.Fatal(err)
	}
	alter := "ALTER ROLE " + pgx.Identifier{role}.Sanitize() + " IN DATABASE " + pgx.Identifier{database}.Sanitize()
	exec(t, d, `CREATE SCHEMA IF NOT EXISTS sp_ext`)
	exec(t, d, alter+` SET search_path = public, sp_ext`)
	t.Cleanup(func() { _, _ = d.Pool.Exec(ctx, alter+" RESET search_path") })

	for range 2 {
		if err := d.SetModuleSearchPath(ctx, []string{"sp_one", "sp_two"}); err != nil {
			t.Fatal(err)
		}
	}
	if got := roleSearchPath(t, d); got != "search_path=public, sp_ext, sp_one, sp_two" {
		t.Fatalf("role setting = %q", got)
	}

	// A search_path in the URL wins over the role's and hides the moved tables, so say so.
	u, err := url.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	q := u.Query()
	q.Set("search_path", "public")
	u.RawQuery = q.Encode()
	pinned := &DB{Pool: d.Pool, url: u.String()}
	if err := pinned.SetModuleSearchPath(ctx, []string{"sp_one"}); err == nil || !strings.Contains(err.Error(), "sp_one") {
		t.Fatalf("a URL-pinned search_path = %v, want an error naming the missing schema", err)
	}
}

// A file that times out on a lock is retried; the lock holder here lets go after the first try.
func TestMigrateSchemaRetriesALockTimeout(t *testing.T) {
	d, _ := openModuleTestDB(t)
	ctx := context.Background()
	defer func(lock, retry time.Duration) { moduleLockTimeout, moduleMigrateRetry = lock, retry }(moduleLockTimeout, moduleMigrateRetry)
	moduleLockTimeout, moduleMigrateRetry = 200*time.Millisecond, 100*time.Millisecond
	exec(t, d, `DROP SCHEMA IF EXISTS lock_mod CASCADE`)
	exec(t, d, `DROP TABLE IF EXISTS public.lock_mod_held`)
	exec(t, d, `CREATE TABLE public.lock_mod_held (id int)`)

	tx, err := d.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `LOCK TABLE public.lock_mod_held IN ACCESS EXCLUSIVE MODE`); err != nil {
		t.Fatal(err)
	}
	go func() {
		time.Sleep(400 * time.Millisecond)
		_ = tx.Rollback(ctx)
	}()
	src := fstest.MapFS{
		"000001_move.up.sql":   {Data: []byte(`ALTER TABLE public.lock_mod_held SET SCHEMA lock_mod;`)},
		"000001_move.down.sql": {Data: []byte(`SELECT 1;`)},
	}
	if err := d.MigrateSchema(ctx, "lock_mod", src); err != nil {
		t.Fatalf("MigrateSchema = %v, want a retry past the lock", err)
	}
	state, err := d.SchemaHealth(ctx, "lock_mod")
	if err != nil || state.Version != 1 || state.Dirty {
		t.Fatalf("health = %+v, %v", state, err)
	}
}

// An old pod locking the child table and then the parent deadlocks a file moving them the
// other way; Postgres aborts the migration, which is retried once the old pod commits.
func TestMigrateSchemaRetriesADeadlock(t *testing.T) {
	d, _ := openModuleTestDB(t)
	ctx := context.Background()
	defer func(lock, retry time.Duration) { moduleLockTimeout, moduleMigrateRetry = lock, retry }(moduleLockTimeout, moduleMigrateRetry)
	moduleLockTimeout, moduleMigrateRetry = 10*time.Second, 100*time.Millisecond
	exec(t, d, `DROP SCHEMA IF EXISTS deadlock_mod CASCADE`)
	exec(t, d, `DROP TABLE IF EXISTS public.deadlock_mod_child, public.deadlock_mod_parent`)
	exec(t, d, `CREATE TABLE public.deadlock_mod_parent (id int PRIMARY KEY)`)
	exec(t, d, `CREATE TABLE public.deadlock_mod_child (parent_id int REFERENCES public.deadlock_mod_parent (id))`)

	tx, err := d.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `LOCK TABLE public.deadlock_mod_child IN ROW EXCLUSIVE MODE`); err != nil {
		t.Fatal(err)
	}
	src := fstest.MapFS{
		"000001_move.up.sql": {Data: []byte(`ALTER TABLE public.deadlock_mod_parent SET SCHEMA deadlock_mod;
ALTER TABLE public.deadlock_mod_child SET SCHEMA deadlock_mod;`)},
		"000001_move.down.sql": {Data: []byte(`SELECT 1;`)},
	}
	done := make(chan error, 1)
	go func() { done <- d.MigrateSchema(ctx, "deadlock_mod", src) }()

	waitFor := func(what, q string) {
		t.Helper()
		for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(20 * time.Millisecond) {
			var n int
			if err := d.Pool.QueryRow(ctx, q).Scan(&n); err != nil {
				t.Fatal(err)
			}
			if n > 0 {
				return
			}
			if time.Now().After(deadline) {
				t.Fatalf("timed out waiting for %s", what)
			}
		}
	}
	waitFor("the migration to block on the child table", `SELECT count(*) FROM pg_locks
		WHERE NOT granted AND relation = 'public.deadlock_mod_child'::regclass`)
	// The migration waited first, so its deadlock check fires first and it is the one aborted.
	if _, err := tx.Exec(ctx, `SELECT count(*) FROM public.deadlock_mod_parent`); err != nil {
		t.Fatalf("old pod's read = %v; want the migration to be the deadlock's victim", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}

	if err := <-done; err != nil {
		t.Fatalf("MigrateSchema = %v, want a retry past the deadlock", err)
	}
	state, err := d.SchemaHealth(ctx, "deadlock_mod")
	if err != nil || state.Version != 1 || state.Dirty {
		t.Fatalf("health = %+v, %v", state, err)
	}
}

// A version a killed or failed run left dirty is run again, and a clean stream leaks no
// connection per run.
func TestMigrateSchemaRecoversADirtyVersionAndClosesItsConnection(t *testing.T) {
	d, _ := openModuleTestDB(t)
	ctx := context.Background()
	exec(t, d, `DROP SCHEMA IF EXISTS dirty_mod CASCADE`)
	src := fstest.MapFS{
		"000001_a.up.sql":   {Data: []byte(`CREATE TABLE IF NOT EXISTS a (id int);`)},
		"000001_a.down.sql": {Data: []byte(`SELECT 1;`)},
		"000002_b.up.sql":   {Data: []byte(`CREATE TABLE IF NOT EXISTS b (id int);`)},
		"000002_b.down.sql": {Data: []byte(`SELECT 1;`)},
	}
	if err := d.MigrateSchema(ctx, "dirty_mod", src); err != nil {
		t.Fatal(err)
	}
	exec(t, d, `DROP TABLE dirty_mod.b`)
	exec(t, d, `UPDATE dirty_mod.schema_migrations SET dirty = true`)

	sessions := func() int {
		var n int
		if err := d.Pool.QueryRow(ctx, `SELECT count(*) FROM pg_stat_activity
			WHERE datname = current_database() AND backend_type = 'client backend'`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	before := sessions()
	for range 3 {
		if err := d.MigrateSchema(ctx, "dirty_mod", src); err != nil {
			t.Fatal(err)
		}
	}
	// A closed connection's backend leaves pg_stat_activity a moment after Close returns;
	// a leaked one never does.
	after := sessions()
	for deadline := time.Now().Add(5 * time.Second); after > before && time.Now().Before(deadline); {
		time.Sleep(20 * time.Millisecond)
		after = sessions()
	}
	if after > before {
		t.Errorf("sessions %d -> %d: each run leaked its migration connection", before, after)
	}
	state, err := d.SchemaHealth(ctx, "dirty_mod")
	if err != nil || state.Version != 2 || state.Dirty {
		t.Fatalf("health = %+v, %v", state, err)
	}
	var b *string
	if err := d.Pool.QueryRow(ctx, `SELECT to_regclass('dirty_mod.b')::text`).Scan(&b); err != nil || b == nil {
		t.Fatalf("dirty version 2 was not run again: %v", err)
	}
}

// Two callers on one key never overlap, so a single-use token is spent once.
func TestWithLockSerializesOneKey(t *testing.T) {
	d, _ := openModuleTestDB(t)
	var inside, overlapped atomic.Int32
	errs := make(chan error, 2)
	for range 2 {
		go func() {
			errs <- d.WithLock(context.Background(), "test-lock", func(context.Context) error {
				if inside.Add(1) > 1 {
					overlapped.Add(1)
				}
				time.Sleep(50 * time.Millisecond)
				inside.Add(-1)
				return nil
			})
		}()
	}
	for range 2 {
		if err := <-errs; err != nil {
			t.Fatalf("WithLock: %v", err)
		}
	}
	if overlapped.Load() != 0 {
		t.Error("two holders of one key ran at once")
	}
}

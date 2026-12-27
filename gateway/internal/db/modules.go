package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"hash/fnv"
	"io"
	"io/fs"
	"log/slog"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/golang-migrate/migrate/v4"
	"github.com/golang-migrate/migrate/v4/database"
	migratepgx "github.com/golang-migrate/migrate/v4/database/pgx/v5"
	"github.com/golang-migrate/migrate/v4/source"
	"github.com/golang-migrate/migrate/v4/source/iofs"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/stdlib"
)

// schemaName is what a feature module's schema may be called; it is also what keeps
// the identifiers below safe to splice into DDL.
var schemaName = regexp.MustCompile(`^[a-z][a-z0-9_]*$`)

// A module migration file waits at most moduleLockTimeout for a lock, so it cannot
// queue a live table's queries behind it; MigrateSchema then retries. Tests shorten both.
var (
	moduleLockTimeout  = 10 * time.Second
	moduleMigrateRetry = 5 * time.Second
)

const (
	moduleMigrateAttempts = 3
	sqlstateLockTimeout   = "55P03" // lock_not_available
	sqlstateDeadlock      = "40P01" // deadlock_detected
)

func checkSchema(schema string) error {
	if len(schema) > 63 || !schemaName.MatchString(schema) || schema == "public" ||
		schema == "information_schema" || strings.HasPrefix(schema, "pg_") {
		return fmt.Errorf("invalid module schema %q", schema)
	}
	return nil
}

// MigrateSchema creates schema and applies src's golang-migrate files to it, recording
// them in <schema>.schema_migrations under that stream's own advisory lock. A file that
// times out on a lock or deadlocks is retried, and a version a failed run left dirty is run
// again once, so a module migration must be safe to re-run after it failed.
func (d *DB) MigrateSchema(ctx context.Context, schema string, src fs.FS) error {
	return d.migrateSchema(ctx, schema, src, false)
}

// MigrateCoreSchema is MigrateSchema for a module core ships: it also refuses, with the core release to
// boot first, what only the history before that module's baseline can finish.
func (d *DB) MigrateCoreSchema(ctx context.Context, schema string, src fs.FS) error {
	return d.migrateSchema(ctx, schema, src, true)
}

func (d *DB) migrateSchema(ctx context.Context, schema string, src fs.FS, inCore bool) error {
	if err := checkSchema(schema); err != nil {
		return err
	}
	if err := d.createSchema(ctx, schema); err != nil {
		return fmt.Errorf("create schema %s: %w", schema, err)
	}
	return retryMigration(ctx, schema, func() error { return d.migrateSchemaOnce(ctx, schema, src, inCore) })
}

func retryMigration(ctx context.Context, stream string, once func() error) error {
	for attempt := 1; ; attempt++ {
		err := once()
		if err == nil || attempt == moduleMigrateAttempts || !retryable(err) {
			return err
		}
		slog.WarnContext(ctx, "migration timed out on a lock or deadlocked; retrying",
			"stream", stream, "attempt", attempt, "error", err)
		select {
		case <-ctx.Done():
			return err
		case <-time.After(time.Duration(attempt) * moduleMigrateRetry):
		}
	}
}

func (d *DB) migrateSchemaOnce(ctx context.Context, schema string, src fs.FS, inCore bool) error {
	files, err := iofs.New(src, ".")
	if err != nil {
		return fmt.Errorf("load %s migrations: %w", schema, err)
	}
	sqlDB, err := d.openSchemaSQL(schema)
	if err != nil {
		_ = files.Close()
		return fmt.Errorf("open sql handle for %s migrations: %w", schema, err)
	}
	driver, err := migratepgx.WithInstance(sqlDB, &migratepgx.Config{
		SchemaName:      schema,
		MigrationsTable: migratepgx.DefaultMigrationsTable,
	})
	if err != nil {
		_ = sqlDB.Close()
		_ = files.Close()
		return fmt.Errorf("init %s migrate driver: %w", schema, err)
	}
	m, err := migrate.NewWithInstance("iofs", files, "pgx", boundedLocks{driver})
	if err != nil {
		_ = driver.Close()
		_ = files.Close()
		return fmt.Errorf("init %s migrator: %w", schema, err)
	}
	// Close returns the driver's dedicated connection; sqlDB.Close alone would leak it.
	defer func() { _, _ = m.Close() }()

	if err := requireBaseline(driver, files, schema, inCore); err != nil {
		return err
	}
	if inCore {
		if err := d.refuseHistoryBeforeBaseline(ctx, driver, files, schema, schema); err != nil {
			return err
		}
	}
	if version, ahead, verr := aheadOfBuildLocked(driver, files); verr != nil {
		return fmt.Errorf("read %s migration version: %w", schema, verr)
	} else if ahead {
		d.warnAhead(ctx, nil, schema, version)
		return nil
	}
	if err := d.upRecoveringDirty(ctx, nil, m, driver, files, schema); err != nil {
		return fmt.Errorf("apply %s migrations: %w", schema, err)
	}
	return nil
}

// upRecoveringDirty runs the version a failed run left dirty once more, so a migration
// must be safe to re-run after it failed. Re-checks ahead-of-build under the lock on error
// so a rolling upgrade never trips on a newer replica's commit.
func (d *DB) upRecoveringDirty(ctx context.Context, log *slog.Logger, m *migrate.Migrate, driver database.Driver, files source.Driver, stream string) error {
	err := m.Up()
	if dirty, ok := errors.AsType[migrate.ErrDirty](err); ok {
		if ferr := forceBack(driver, files, dirty.Version); ferr != nil {
			return fmt.Errorf("%w (recovering: %w)", err, ferr)
		}
		if version, ahead, aerr := aheadOfBuildLocked(driver, files); aerr == nil && ahead {
			d.warnAhead(ctx, log, stream, version)
			return nil
		}
		slog.WarnContext(ctx, "running a migration again that a failed run left dirty",
			"stream", stream, "version", dirty.Version)
		err = m.Up()
	}
	if errors.Is(err, migrate.ErrNoChange) {
		return nil
	}
	if err != nil {
		if version, ahead, aerr := aheadOfBuildLocked(driver, files); aerr == nil && ahead {
			d.warnAhead(ctx, log, stream, version)
			return nil
		}
	}
	return err
}

// openSchemaSQL opens the migration handle with schema first on its search_path, so a
// module migration's unqualified DDL lands in its own schema rather than in public.
func (d *DB) openSchemaSQL(schema string) (*sql.DB, error) {
	cfg, err := pgx.ParseConfig(d.url)
	if err != nil {
		return nil, err
	}
	cfg.RuntimeParams["search_path"] = pgx.Identifier{schema}.Sanitize() + ", public"
	return stdlib.OpenDB(*cfg), nil
}

// boundedLocks runs each migration file under lock_timeout. It is set around the file,
// not on the connection, so waiting for another replica's migration lock stays unbounded.
type boundedLocks struct{ database.Driver }

func (b boundedLocks) Run(migration io.Reader) error {
	set := fmt.Sprintf("SET lock_timeout = %d", moduleLockTimeout.Milliseconds())
	if err := b.Driver.Run(strings.NewReader(set)); err != nil {
		return err
	}
	err := b.Driver.Run(migration)
	if rerr := b.Driver.Run(strings.NewReader("RESET lock_timeout")); err == nil {
		err = rerr
	}
	return err
}

// forceBack marks the version before the dirty one as applied, under the stream's lock,
// unless another replica already repaired it or the dirty version is not in this build.
func forceBack(driver database.Driver, files source.Driver, seen int) error {
	if err := driver.Lock(); err != nil {
		return err
	}
	defer func() { _ = driver.Unlock() }()
	version, dirty, err := driver.Version()
	if err != nil || !dirty || version != seen {
		return err
	}
	body, _, err := files.ReadUp(uint(version))
	if err != nil {
		return fmt.Errorf("dirty version %d is not in this build: %w", version, err)
	}
	_ = body.Close()
	prev := database.NilVersion
	switch p, err := files.Prev(uint(version)); {
	case err == nil:
		prev = int(p)
	case !errors.Is(err, fs.ErrNotExist):
		return err
	}
	return driver.SetVersion(prev, false)
}

// retryable is a lock timeout or a deadlock; either way Postgres rolled the whole file back.
func retryable(err error) bool {
	if pgErr, ok := errors.AsType[*pgconn.PgError](err); ok {
		return pgErr.Code == sqlstateLockTimeout || pgErr.Code == sqlstateDeadlock
	}
	if dbErr, ok := errors.AsType[database.Error](err); ok && dbErr.OrigErr != nil {
		return retryable(dbErr.OrigErr)
	}
	if dbErr, ok := errors.AsType[*database.Error](err); ok && dbErr.OrigErr != nil {
		return retryable(dbErr.OrigErr)
	}
	return false
}

// createSchema serializes on a lock of its own: two replicas racing CREATE SCHEMA can
// both see it missing. It never runs CREATE SCHEMA for a schema that exists: that needs
// CREATE on the database even with IF NOT EXISTS, which a DBA-provided schema avoids.
func (d *DB) createSchema(ctx context.Context, schema string) error {
	h := fnv.New64a()
	_, _ = h.Write([]byte("poseidon-module-schema:" + schema))
	return pgx.BeginFunc(ctx, d.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock($1)`, int64(h.Sum64())); err != nil {
			return err
		}
		var exists bool
		err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM pg_namespace WHERE nspname = $1)`, schema).Scan(&exists)
		if err != nil || exists {
			return err
		}
		_, err = tx.Exec(ctx, "CREATE SCHEMA "+pgx.Identifier{schema}.Sanitize())
		return err
	})
}

// withAdvisoryLockTx runs fn inside a transaction holding an advisory lock on key so callers
// can execute SQL on tx without borrowing a second pool connection (safe with pool_max_conns=1).
func (d *DB) withAdvisoryLockTx(ctx context.Context, key string, fn func(context.Context, pgx.Tx) error) error {
	return pgx.BeginFunc(ctx, d.Pool, func(tx pgx.Tx) error {
		h := fnv.New64a()
		_, _ = h.Write([]byte(key))
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock($1)`, int64(h.Sum64())); err != nil {
			return err
		}
		return fn(ctx, tx)
	})
}

// SetModuleSearchPath appends schemas to the gateway role's search_path here, so an unqualified
// name finds a moved table; it errors when a new connection misses one (DATABASE_URL's wins).
func (d *DB) SetModuleSearchPath(ctx context.Context, schemas []string) error {
	for _, s := range schemas {
		if err := checkSchema(s); err != nil {
			return err
		}
	}
	err := d.withAdvisoryLockTx(ctx, "poseidon-module-search-path", func(ctx context.Context, tx pgx.Tx) error {
		var current, role, dbName, source string
		if err := d.queryFresh(ctx,
			`SELECT current_setting('search_path'), current_user, current_database(), `+
				`(SELECT source FROM pg_settings WHERE name = 'search_path')`,
			&current, &role, &dbName, &source); err != nil {
			return err
		}
		if slices.Contains(schemas, role) {
			return fmt.Errorf("module schema %q matches gateway role %q and would shadow public via $user", role, role)
		}
		entries := searchPathEntries(current)
		if len(entries) == 0 {
			entries = []string{`"$user"`, "public"}
		}
		seen := normalized(entries)
		path := slices.Clone(entries)
		var missing []string
		for _, s := range schemas {
			if !slices.Contains(seen, s) {
				missing = append(missing, s)
				path = append(path, pgx.Identifier{s}.Sanitize())
				seen = append(seen, s)
			}
		}
		if len(missing) == 0 {
			return nil
		}
		if source == "client" || source == "session" || source == "override" {
			return fmt.Errorf("new connections override search_path (%s=%q), which lacks %v and cannot be updated via ALTER ROLE", source, current, missing)
		}
		_, err := tx.Exec(ctx, fmt.Sprintf("ALTER ROLE %s IN DATABASE %s SET search_path = %s",
			pgx.Identifier{role}.Sanitize(), pgx.Identifier{dbName}.Sanitize(), strings.Join(path, ", ")))
		return err
	})
	if err != nil {
		return err
	}
	// Reset unconditionally so this replica drops idle connections opened before ALTER ROLE.
	d.Pool.Reset()
	var got string
	if err := d.queryFresh(ctx, `SELECT current_setting('search_path')`, &got); err != nil {
		return err
	}
	seen := normalized(searchPathEntries(got))
	if missing := slices.DeleteFunc(slices.Clone(schemas), func(s string) bool { return slices.Contains(seen, s) }); len(missing) > 0 {
		return fmt.Errorf("new connections use search_path %q, which lacks %v", got, missing)
	}
	return nil
}

// queryFresh runs q on a new connection, which reads the role's settings as they stand.
func (d *DB) queryFresh(ctx context.Context, q string, dest ...any) error {
	conn, err := pgx.Connect(ctx, d.url)
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close(context.WithoutCancel(ctx)) }()
	return conn.QueryRow(ctx, q).Scan(dest...)
}

// searchPathEntries splits a search_path value into its entries as written.
func searchPathEntries(value string) []string {
	var out []string
	var cur strings.Builder
	quoted := false
	flush := func() {
		if e := strings.TrimSpace(cur.String()); e != "" {
			out = append(out, e)
		}
		cur.Reset()
	}
	for _, r := range value {
		switch {
		case r == '"':
			quoted = !quoted
			cur.WriteRune(r)
		case r == ',' && !quoted:
			flush()
		default:
			cur.WriteRune(r)
		}
	}
	flush()
	return out
}

func unquoteIdent(e string) string {
	if len(e) >= 2 && strings.HasPrefix(e, `"`) && strings.HasSuffix(e, `"`) {
		return strings.ReplaceAll(e[1:len(e)-1], `""`, `"`)
	}
	return strings.ToLower(e)
}

func normalized(entries []string) []string {
	out := make([]string, len(entries))
	for i, e := range entries {
		out[i] = unquoteIdent(e)
	}
	return out
}

// SchemaHealth is Health for the migration stream a module keeps in schema.
func (d *DB) SchemaHealth(ctx context.Context, schema string) (MigrationState, error) {
	if err := checkSchema(schema); err != nil {
		return MigrationState{}, err
	}
	var state MigrationState
	err := d.Pool.QueryRow(ctx, `SELECT version, dirty FROM `+
		pgx.Identifier{schema, migratepgx.DefaultMigrationsTable}.Sanitize()+` LIMIT 1`).Scan(&state.Version, &state.Dirty)
	if errors.Is(err, pgx.ErrNoRows) {
		return MigrationState{}, nil
	}
	return state, err
}

// baselineTable finds a baseline's CREATE TABLEs: they are the tables these refusals probe for.
var baselineTable = regexp.MustCompile(`(?i)\bcreate\s+table\s+(?:if\s+not\s+exists\s+)?(?:"?\w+"?\.)?"?(\w+)"?`)

// refuseHistoryBeforeBaseline refuses what only the history before a stream's baseline can finish: a fresh
// module stream whose tables an older core left in public, or a stream an older release left dirty at the
// baseline's version with its tables in place. It runs before Up, so schema_migrations stays as it was.
func (d *DB) refuseHistoryBeforeBaseline(ctx context.Context, driver database.Driver, files source.Driver, stream, schema string) error {
	if err := driver.Lock(); err != nil {
		return err
	}
	defer func() { _ = driver.Unlock() }()
	version, dirty, err := driver.Version()
	if err != nil {
		return err
	}
	first, err := files.First()
	if err != nil {
		return err
	}
	fresh := version == database.NilVersion && stream != "core"
	if !fresh && (!dirty || version < 0 || uint(version) != first) {
		return nil
	}
	body, name, err := files.ReadUp(first)
	if err != nil {
		return err
	}
	raw, err := io.ReadAll(body)
	_ = body.Close()
	if err != nil || name != "baseline" {
		return err
	}
	var tables []string
	for _, m := range baselineTable.FindAllStringSubmatch(string(raw), -1) {
		tables = append(tables, m[1])
	}
	in := []string{"public", schema}
	if fresh {
		in = in[:1]
	}
	var found []string
	if err := d.Pool.QueryRow(ctx, `SELECT coalesce(array_agg(tablename::text ORDER BY tablename), '{}')
		FROM pg_tables WHERE schemaname = ANY($1) AND tablename = ANY($2)`, in, tables).Scan(&found); err != nil {
		return fmt.Errorf("look for %s baseline tables in %v: %w", stream, in, err)
	}
	switch {
	case len(found) == 0:
		return nil
	case fresh:
		return baselineRefusalf("public.%s predates the %s baseline: enable the %s module on poseidon-core %s first (or drop those public tables)",
			strings.Join(found, ", public."), stream, strings.ReplaceAll(stream, "_", "-"), lastHistoryRelease)
	default:
		return baselineRefusalf("%s migration %d is dirty from a release before the baseline: boot poseidon-core %s once to finish it (a fresh install cut off mid-baseline: drop its tables)",
			stream, version, lastHistoryRelease)
	}
}

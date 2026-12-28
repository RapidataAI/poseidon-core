// Package db is the gateway's Postgres system-of-record (chats, messages,
// and the Vessel projection/outbox). See docs/design/chat.md.
//
// DATABASE_URL is mandatory: Open refuses an empty one, so every *DB a running
// gateway holds has a live Pool.
package db

import (
	"context"
	"database/sql"
	"embed"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"strings"
	"time"

	"github.com/golang-migrate/migrate/v4"
	"github.com/golang-migrate/migrate/v4/database"
	migratepgx "github.com/golang-migrate/migrate/v4/database/pgx/v5"
	"github.com/golang-migrate/migrate/v4/source"
	"github.com/golang-migrate/migrate/v4/source/iofs"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	_ "github.com/jackc/pgx/v5/stdlib" // registers the "pgx" database/sql driver for migrations

	"github.com/RapidataAI/poseidon-core/pkg/obs"
)

//go:embed migrations/*.sql
var migrationsFS embed.FS

// Config controls the gateway's Postgres connection.
type Config struct {
	// URL is a libpq/pgx connection string (DATABASE_URL).
	URL string
	// AutoMigrate runs embedded golang-migrate migrations on Open. Defaults to
	// true; set false to manage migrations out of band.
	AutoMigrate bool
	// Metrics counts boots on a database migrated past this build; nil-safe.
	Metrics *obs.GatewayMetrics
}

// ConfigFromEnv reads the database config from the environment.
func ConfigFromEnv(getenv func(string) string) Config {
	return Config{
		URL:         getenv("DATABASE_URL"),
		AutoMigrate: getenv("DATABASE_DISABLE_AUTOMIGRATE") == "",
	}
}

// DB wraps a pgx connection pool.
type DB struct {
	Pool    *pgxpool.Pool
	url     string // retained for opening a database/sql handle for migrations
	metrics *obs.GatewayMetrics

	queue keyQueue // WithLock
}

// Wrap is a DB on pool, already migrated, whose migrations reopen url.
func Wrap(pool *pgxpool.Pool, url string) *DB { return &DB{Pool: pool, url: url} }

// Open connects to Postgres and (optionally) runs migrations. An empty URL is an
// error: the gateway does not run without a database.
func Open(ctx context.Context, cfg Config, log *slog.Logger) (*DB, error) {
	if log == nil {
		log = slog.Default()
	}
	if cfg.URL == "" {
		return nil, errors.New("DATABASE_URL is required")
	}

	poolCfg, err := parsePoolConfig(cfg.URL)
	if err != nil {
		return nil, fmt.Errorf("parse DATABASE_URL: %w", err)
	}
	// Every query becomes a child span of the request that issued it, plus a
	// db.client.operation.duration sample — so "the board took 8 seconds" resolves
	// to a specific statement rather than to the handler that ran it. The tracer
	// uses the global providers, so it is inert until SetupTraces installs an SDK.
	//
	// Span names stay at the statement's leading verb and table (otelpgx's default);
	// the full SQL still rides the span as its query text. Query PARAMETERS are
	// excluded (also the default, and it must stay that way): prompt bodies and
	// message text travel as bind parameters, and none of that belongs on a span.
	//
	// No pool-acquire spans: one per query would swamp the traces; pool saturation is read from the
	// pool's gauges and the acquire wait histogram instead.
	poolCfg.ConnConfig.Tracer = NewTracer(cfg.Metrics)

	connCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	pool, err := pgxpool.NewWithConfig(connCtx, poolCfg)
	if err != nil {
		return nil, fmt.Errorf("create pgx pool: %w", err)
	}
	if err := pool.Ping(connCtx); err != nil {
		pool.Close()
		return nil, fmt.Errorf("ping postgres: %w", err)
	}

	d := &DB{Pool: pool, url: cfg.URL, metrics: cfg.Metrics}
	if err := cfg.Metrics.ObservePool(func() obs.PoolStats {
		st := pool.Stat()
		return obs.PoolStats{Acquired: int64(st.AcquiredConns()), Idle: int64(st.IdleConns()),
			Constructing: int64(st.ConstructingConns()), Max: int64(st.MaxConns())}
	}); err != nil {
		log.Warn("database pool gauges unavailable", "error", err)
	}
	if cfg.AutoMigrate {
		if err := d.Migrate(ctx, log); err != nil {
			pool.Close()
			return nil, fmt.Errorf("run migrations: %w", err)
		}
	}
	log.Info("gateway database connected", "automigrate", cfg.AutoMigrate)
	return d, nil
}

// defaultMaxConns sizes the pool when DATABASE_URL sets no pool_max_conns: pgxpool's own default,
// max(4, NumCPU), follows the node's CPU count, not the gateway's load.
const defaultMaxConns = 25

func parsePoolConfig(url string) (*pgxpool.Config, error) {
	cfg, err := pgxpool.ParseConfig(url)
	if err != nil {
		return nil, err
	}
	if !strings.Contains(url, "pool_max_conns=") {
		cfg.MaxConns = defaultMaxConns
	}
	return cfg, nil
}

// Migrate applies all embedded up-migrations idempotently. Safe to call on every
// boot; migrate records the schema version and applies only what is missing.
func (d *DB) Migrate(ctx context.Context, log *slog.Logger) error {
	if err := retryMigration(ctx, "core", func() error { return d.migrateCoreOnce(ctx, log) }); err != nil {
		return err
	}
	if log != nil {
		log.Info("gateway database migrations applied")
	}
	return nil
}

func (d *DB) migrateCoreOnce(ctx context.Context, log *slog.Logger) error {
	src, err := iofs.New(migrationsFS, "migrations")
	if err != nil {
		return fmt.Errorf("load embedded migrations: %w", err)
	}
	// golang-migrate's pgx/v5 driver wraps a database/sql handle. We open a
	// short-lived one purely for migrations rather than borrowing from the
	// pgxpool, so the migration's advisory lock + DDL don't tie up a pool conn.
	sqlDB, err := sql.Open("pgx", d.url)
	if err != nil {
		_ = src.Close()
		return fmt.Errorf("open sql handle for migrations: %w", err)
	}
	driver, err := migratepgx.WithInstance(sqlDB, &migratepgx.Config{})
	if err != nil {
		_ = sqlDB.Close()
		_ = src.Close()
		return fmt.Errorf("init migrate driver: %w", err)
	}
	m, err := migrate.NewWithInstance("iofs", src, "pgx", boundedLocks{driver})
	if err != nil {
		_ = driver.Close()
		_ = src.Close()
		return fmt.Errorf("init migrator: %w", err)
	}
	// Close returns the driver's dedicated connection; sqlDB.Close alone would leak it.
	defer func() { _, _ = m.Close() }()
	if err := requireBaseline(driver, src, "core", true); err != nil {
		return err
	}
	if err := d.refuseHistoryBeforeBaseline(ctx, driver, src, "core", "public"); err != nil {
		return err
	}
	if err := d.refuseUnmovedAttachments(ctx); err != nil {
		return err
	}
	if version, ahead, err := aheadOfBuildLocked(driver, src); err != nil {
		return fmt.Errorf("read migration version: %w", err)
	} else if ahead {
		d.warnAhead(ctx, log, "core", version)
		return nil
	}
	if err := d.upRecoveringDirty(ctx, log, m, driver, src, "core"); err != nil {
		return fmt.Errorf("apply migrations: %w", err)
	}
	return nil
}

// BaselineRefusal is a stream Migrate refused because only an older release can finish it; its text names no data, so /health may show it.
type BaselineRefusal struct{ msg string }

func (e *BaselineRefusal) Error() string { return e.msg }

func baselineRefusalf(format string, args ...any) error {
	return &BaselineRefusal{msg: fmt.Sprintf(format, args...)}
}

// lastHistoryRelease is the newest poseidon-core release that carries the full history of core's streams.
const lastHistoryRelease = "v0.1.190"

// lastAttachmentMover is the newest poseidon-core release that moves attachment bytes to the blob store.
const lastAttachmentMover = "v0.1.273"

// refuseUnmovedAttachments refuses a database whose attachments still hold bytes, which this build cannot serve.
func (d *DB) refuseUnmovedAttachments(ctx context.Context) error {
	var column, unmoved bool
	if err := d.Pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM information_schema.columns
		WHERE table_schema = 'public' AND table_name = 'message_attachments' AND column_name = 'data')`).Scan(&column); err != nil {
		return fmt.Errorf("look for attachment bytes: %w", err)
	}
	if !column {
		return nil
	}
	if err := d.Pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM public.message_attachments WHERE data IS NOT NULL)`).Scan(&unmoved); err != nil {
		return fmt.Errorf("look for attachment bytes: %w", err)
	}
	if unmoved {
		return baselineRefusalf("message_attachments still holds bytes: run poseidon-core %s with an attachments blob store until it logs \"attachment bytes left in Postgres\" with remaining=0",
			lastAttachmentMover)
	}
	return nil
}

// requireBaseline refuses a stream migrated short of its baseline, the oldest migration in src; inCore
// names the core release that still carries the history before it.
func requireBaseline(driver database.Driver, src source.Driver, stream string, inCore bool) error {
	version, _, err := driver.Version()
	if err != nil {
		return fmt.Errorf("read migration version: %w", err)
	}
	baseline, err := src.First()
	if err != nil || version == database.NilVersion || uint(version) >= baseline {
		return err
	}
	switch {
	case !inCore:
		return baselineRefusalf("database is at %s migration %d, before its oldest migration %d: upgrade through a release of the module that still ships the migrations in between",
			stream, version, baseline)
	case stream == "core":
		return baselineRefusalf("database is at core migration %d, before the %d baseline: upgrade through poseidon-core %s first",
			version, baseline, lastHistoryRelease)
	}
	return baselineRefusalf("database is at %s migration %d, before the %d baseline: enable the %s module on poseidon-core %s first (or drop schema %[1]s)",
		stream, version, baseline, strings.ReplaceAll(stream, "_", "-"), lastHistoryRelease)
}

// aheadOfBuildLocked reads the stream's version under driver.Lock so a rolling upgrade never races
// another replica's in-flight migration.
func aheadOfBuildLocked(driver database.Driver, src source.Driver) (uint, bool, error) {
	if err := driver.Lock(); err != nil {
		return 0, false, err
	}
	defer func() { _ = driver.Unlock() }()
	version, dirty, err := driver.Version()
	if err != nil || dirty || version == database.NilVersion || version < 0 {
		return 0, false, err
	}
	newest, err := src.First()
	if errors.Is(err, fs.ErrNotExist) {
		return uint(version), false, nil
	}
	for err == nil {
		var next uint
		if next, err = src.Next(newest); err == nil {
			newest = next
		}
	}
	if !errors.Is(err, fs.ErrNotExist) {
		return uint(version), false, err
	}
	return uint(version), uint(version) > newest, nil
}

func (d *DB) warnAhead(ctx context.Context, log *slog.Logger, stream string, version uint) {
	if log == nil {
		log = slog.Default()
	}
	log.WarnContext(ctx, "database is migrated past this build; running without migrating it",
		"stream", stream, "version", version)
	d.metrics.RecordMigrationsAhead(ctx, stream)
}

// MigrationState is the health view of golang-migrate's schema_migrations
// bookkeeping: the applied version and whether a migration died half-way
// (dirty), which blocks every future migration until repaired.
type MigrationState struct {
	Version uint `json:"version"`
	Dirty   bool `json:"dirty"`
}

// Health reports live DB reachability plus the migration state, both read
// through the pool so one round-trip answers both questions. Callers own the
// timeout via ctx.
func (d *DB) Health(ctx context.Context) (MigrationState, error) {
	var state MigrationState
	err := d.Pool.QueryRow(ctx,
		`SELECT version, dirty FROM schema_migrations LIMIT 1`,
	).Scan(&state.Version, &state.Dirty)
	return state, err
}

// WithLock runs fn holding a transaction-scoped advisory lock on key, so replicas
// take turns at it. The lock is released when fn returns. Callers in this process queue before they take a
// connection, so a burst on one key never holds more than one.
func (d *DB) WithLock(ctx context.Context, key string, fn func(context.Context) error) error {
	leave, err := d.queue.enter(ctx, key)
	if err != nil {
		return fmt.Errorf("db: lock %s: %w", key, err)
	}
	defer leave()
	return pgx.BeginFunc(ctx, d.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1, 0))`, key); err != nil {
			return fmt.Errorf("db: lock %s: %w", key, err)
		}
		return fn(ctx)
	})
}

// Close releases the connection pool.
func (d *DB) Close() {
	d.Pool.Close()
}

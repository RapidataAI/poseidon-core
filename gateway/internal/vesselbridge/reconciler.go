// Package vesselbridge is the DB→K8s half of the bridge: a reconciler loop that applies the
// spawn requests on vessels rows as idempotent Vessel-CR creates. A spawn writes its request
// in the same transaction as its records, so the DB never says "spawned" with no CR asked for;
// apply is idempotent on the vessel name, so at-least-once delivery re-applies harmlessly.
package vesselbridge

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"time"

	"github.com/RapidataAI/poseidon-core/gateway/internal/db"
	"github.com/RapidataAI/poseidon-core/gateway/internal/db/sqlc"
	"github.com/RapidataAI/poseidon-core/gateway/internal/vessel"
)

// defaults for the reconciler loop.
const (
	defaultInterval    = 5 * time.Second
	defaultBatchSize   = 32
	defaultMaxAttempts = 8 // then parked for a human, spawn_error saying why
)

// Applier creates a vessel's CR from its spawn request, idempotent on the name. The
// vessel.Router implements it.
type Applier interface {
	ApplySpawn(ctx context.Context, vesselName string, spec vessel.IntentSpec) error
}

// spawnQueries is the slice of sqlc the reconciler needs; *sqlc.Queries satisfies it.
type spawnQueries interface {
	ListPendingSpawns(ctx context.Context, arg sqlc.ListPendingSpawnsParams) ([]sqlc.ListPendingSpawnsRow, error)
	MarkSpawnApplied(ctx context.Context, name string) error
	FailSpawn(ctx context.Context, arg sqlc.FailSpawnParams) error
}

// Reconciler applies pending spawn requests on an interval.
type Reconciler struct {
	q           spawnQueries
	applier     Applier
	interval    time.Duration
	batchSize   int32
	maxAttempts int
	log         *slog.Logger
}

// NewReconciler builds a reconciler over a live database; applier is required.
func NewReconciler(database *db.DB, applier Applier, log *slog.Logger) *Reconciler {
	if log == nil {
		log = slog.Default()
	}
	return &Reconciler{
		q:           sqlc.New(database.Pool),
		applier:     applier,
		interval:    defaultInterval,
		batchSize:   defaultBatchSize,
		maxAttempts: defaultMaxAttempts,
		log:         log,
	}
}

// Run applies spawn requests until ctx is cancelled. Blocks; start it in a goroutine.
func (rc *Reconciler) Run(ctx context.Context) {
	rc.log.Info("spawn reconciler started", "interval", rc.interval, "batch", rc.batchSize)
	ticker := time.NewTicker(rc.interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			rc.log.Info("spawn reconciler stopped")
			return
		case <-ticker.C:
			if n, err := rc.drainOnce(ctx); err != nil {
				rc.log.Warn("spawn drain failed", "error", err)
			} else if n > 0 {
				rc.log.Info("spawn drain", "applied_or_failed", n)
			}
		}
	}
}

// drainOnce applies up to batchSize pending spawns and returns how many it acted on. A
// failed apply is recorded and retried until maxAttempts; it never aborts the batch.
func (rc *Reconciler) drainOnce(ctx context.Context) (int, error) {
	rows, err := rc.q.ListPendingSpawns(ctx, sqlc.ListPendingSpawnsParams{MaxAttempts: int32(rc.maxAttempts), Lim: rc.batchSize})
	if err != nil {
		return 0, err
	}
	for _, row := range rows {
		if err := rc.apply(ctx, row); err != nil {
			rc.fail(ctx, row, err)
		} else if err := rc.q.MarkSpawnApplied(ctx, row.Name); err != nil {
			// Applied but unmarked: the next tick's re-apply is a no-op.
			rc.log.Warn("mark spawn applied failed", "vessel", row.Name, "error", err)
		}
	}
	return len(rows), nil
}

func (rc *Reconciler) apply(ctx context.Context, row sqlc.ListPendingSpawnsRow) error {
	var spec vessel.IntentSpec
	if err := json.Unmarshal(row.SpawnSpec, &spec); err != nil {
		return errors.Join(errBadSpec, err)
	}
	return rc.applier.ApplySpawn(ctx, row.Name, spec)
}

// errBadSpec marks an unparseable spawn spec, which no retry fixes.
var errBadSpec = errors.New("unparseable spawn spec")

// fail counts a failed apply, parking the request at maxAttempts, or at once for a bad spec.
func (rc *Reconciler) fail(ctx context.Context, row sqlc.ListPendingSpawnsRow, applyErr error) {
	attempts := row.SpawnAttempts + 1
	if errors.Is(applyErr, errBadSpec) {
		attempts = int32(rc.maxAttempts)
	}
	msg := applyErr.Error()
	if err := rc.q.FailSpawn(ctx, sqlc.FailSpawnParams{Name: row.Name, Attempts: attempts, Error: &msg}); err != nil {
		rc.log.Warn("record spawn failure failed", "vessel", row.Name, "error", err)
	}
	rc.log.Warn("spawn apply failed", "vessel", row.Name, "attempts", attempts,
		"parked", int(attempts) >= rc.maxAttempts, "error", applyErr)
}

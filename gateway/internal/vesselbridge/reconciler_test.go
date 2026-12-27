package vesselbridge

import (
	"context"
	"errors"
	"log/slog"
	"testing"

	"github.com/RapidataAI/poseidon-core/gateway/internal/db/sqlc"
	"github.com/RapidataAI/poseidon-core/gateway/internal/vessel"
)

// fakeQueries records what the reconciler did, without a database.
type fakeQueries struct {
	pending []sqlc.ListPendingSpawnsRow
	applied []string
	failed  []sqlc.FailSpawnParams
}

func (f *fakeQueries) ListPendingSpawns(context.Context, sqlc.ListPendingSpawnsParams) ([]sqlc.ListPendingSpawnsRow, error) {
	return f.pending, nil
}
func (f *fakeQueries) MarkSpawnApplied(_ context.Context, name string) error {
	f.applied = append(f.applied, name)
	return nil
}
func (f *fakeQueries) FailSpawn(_ context.Context, arg sqlc.FailSpawnParams) error {
	f.failed = append(f.failed, arg)
	return nil
}

type fakeApplier struct {
	calls []string
	err   error
}

func (a *fakeApplier) ApplySpawn(_ context.Context, name string, _ vessel.IntentSpec) error {
	a.calls = append(a.calls, name)
	return a.err
}

func spawnRow(name string, attempts int32, spec string) sqlc.ListPendingSpawnsRow {
	return sqlc.ListPendingSpawnsRow{Name: name, SpawnAttempts: attempts, SpawnSpec: []byte(spec)}
}

func newTestReconciler(q spawnQueries, a Applier) *Reconciler {
	return &Reconciler{q: q, applier: a, interval: defaultInterval, batchSize: defaultBatchSize, maxAttempts: defaultMaxAttempts, log: slog.Default()}
}

func TestDrainOnceAppliesAndMarks(t *testing.T) {
	q := &fakeQueries{pending: []sqlc.ListPendingSpawnsRow{spawnRow("node-a", 0, `{"prompt":"hi","ownerEmail":"a@example.com"}`)}}
	a := &fakeApplier{}
	if n, err := newTestReconciler(q, a).drainOnce(context.Background()); err != nil || n != 1 {
		t.Fatalf("drainOnce = %d, %v", n, err)
	}
	if len(a.calls) != 1 || len(q.applied) != 1 || len(q.failed) != 0 {
		t.Fatalf("calls %v, applied %v, failed %+v", a.calls, q.applied, q.failed)
	}
}

func TestDrainOnceCountsFailuresAndParksBadSpecs(t *testing.T) {
	q := &fakeQueries{pending: []sqlc.ListPendingSpawnsRow{spawnRow("node-a", 2, `{}`), spawnRow("node-b", 0, `{not json`)}}
	a := &fakeApplier{err: errors.New("boom")}
	newTestReconciler(q, a).drainOnce(context.Background())
	if len(q.applied) != 0 || len(q.failed) != 2 {
		t.Fatalf("applied %v, failed %+v", q.applied, q.failed)
	}
	if q.failed[0].Attempts != 3 {
		t.Errorf("a failed apply counts one attempt: %+v", q.failed[0])
	}
	if q.failed[1].Attempts != defaultMaxAttempts || len(a.calls) != 1 {
		t.Errorf("a bad spec parks at once without reaching the applier: %+v, calls %v", q.failed[1], a.calls)
	}
}

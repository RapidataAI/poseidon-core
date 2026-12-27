package vesselbridge

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"testing"

	"github.com/RapidataAI/poseidon-core/gateway/internal/db/dbtest"
	"github.com/RapidataAI/poseidon-core/gateway/internal/db/sqlc"
	"github.com/RapidataAI/poseidon-core/gateway/internal/vessel"
)

// A spawn request is listed until applied, counts its failures, and drops out once parked.
func TestSpawnRoundTripIntegration(t *testing.T) {
	ctx := context.Background()
	database := dbtest.OpenDB(t)
	q := sqlc.New(database.Pool)
	owner, err := q.InsertUserKeepingName(ctx, sqlc.InsertUserKeepingNameParams{Email: "spawn-owner@example.com", DisplayName: "Owner"})
	if err != nil {
		t.Fatal(err)
	}
	spec, _ := json.Marshal(vessel.IntentSpec{Prompt: "do the thing", OwnerEmail: "spawn-owner@example.com"})
	name, parked := vessel.NewName(), vessel.NewName()
	for _, n := range []string{name, parked} {
		if err := q.EnqueueSpawn(ctx, sqlc.EnqueueSpawnParams{Name: n, OwnerID: owner.ID, SpawnSpec: spec}); err != nil {
			t.Fatal(err)
		}
	}
	if err := q.FailSpawn(ctx, sqlc.FailSpawnParams{Name: parked, Attempts: defaultMaxAttempts}); err != nil {
		t.Fatal(err)
	}
	pending := func() map[string]int32 {
		t.Helper()
		rows, err := q.ListPendingSpawns(ctx, sqlc.ListPendingSpawnsParams{MaxAttempts: defaultMaxAttempts, Lim: 1000})
		if err != nil {
			t.Fatal(err)
		}
		out := map[string]int32{}
		for _, r := range rows {
			out[r.Name] = r.SpawnAttempts
		}
		return out
	}
	rc := &Reconciler{q: q, applier: &recApplier{err: errors.New("boom")}, interval: defaultInterval,
		batchSize: 1000, maxAttempts: defaultMaxAttempts, log: slog.Default()}
	if _, err := rc.drainOnce(ctx); err != nil {
		t.Fatal(err)
	}
	if got := pending(); got[name] != 1 {
		t.Fatalf("after one failed apply, pending = %v; want %s at 1 attempt", got, name)
	} else if _, ok := got[parked]; ok {
		t.Fatalf("a parked spawn must not be listed: %v", got)
	}
	rc.applier = &recApplier{}
	if _, err := rc.drainOnce(ctx); err != nil {
		t.Fatal(err)
	}
	if _, ok := pending()[name]; ok {
		t.Fatal("an applied spawn must not be listed")
	}
}

type recApplier struct{ err error }

func (a *recApplier) ApplySpawn(context.Context, string, vessel.IntentSpec) error { return a.err }

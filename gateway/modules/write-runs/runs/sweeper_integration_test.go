package runs

import (
	"context"
	"log/slog"
	"testing"

	"github.com/RapidataAI/poseidon-core/pkg/runspec"
)

type noPods struct{}

func (noPods) Prepare(context.Context, string) (RunPodLaunch, error) {
	return func(context.Context, Run) error { return nil }, nil
}

// In pod mode the sweep fails at once an execution started for a vessel's sidecar that no sidecar
// claimed, and leaves a run pod's and an already claimed one running.
func TestPodModeSweepFailsUnlaunchedRunsIntegration(t *testing.T) {
	store := openTestStore(t)
	ctx := context.Background()
	start := func(vessel string, inPod, claim bool) int64 {
		run := mustStartRun(t, store, testProposal(vessel, "noop"), 1, inPod)
		if claim {
			if _, err := store.ClaimNext(ctx, vessel); err != nil {
				t.Fatal(err)
			}
		}
		return run.ID
	}
	orphan, inPod, claimed := start("session-o", false, false), start("session-p", true, false), start("session-c", false, true)
	d := NewDecider(store, nil, nil, nil)
	d.Pods = noPods{}
	d.sweep(ctx, slog.New(slog.DiscardHandler))
	for id, want := range map[int64]string{orphan: runspec.StatusFailed, inPod: runspec.StatusRunning, claimed: runspec.StatusRunning} {
		if got, _ := store.Get(ctx, id); got.Status != want || (id == orphan) != (got.RunsUsed == 0) {
			t.Errorf("run %d = %s with %d used, want %s and the orphan's unit back", id, got.Status, got.RunsUsed, want)
		}
	}
}

package runs

import (
	"context"
	"log/slog"
	"time"

	"github.com/RapidataAI/poseidon-core/pkg/runspec"
)

const (
	// sweepInterval is how often grants and in-flight runs are re-checked. A
	// minute is well inside the shortest thing being enforced (a 30-minute
	// default TTL), and the atomic start check means the sweeper is a janitor,
	// not a gate: a run can never slip through because the sweep was late.
	sweepInterval = time.Minute

	// stuckGrace is added to a run's own timeout before the sweeper declares it
	// dead, so a runner that is just finishing its final report isn't failed out
	// from under itself.
	stuckGrace = 2 * time.Minute

	// claimWindow bounds how long a started run may wait for its runner to claim
	// it. It covers waking a slept pod; the run's own timeout starts at the claim.
	claimWindow = 30 * time.Minute
)

// RunSweeper keeps run state honest against the two things the request path
// cannot observe: time passing, and a runner that never comes back.
//
//   - Expired grants and undecided proposals are retired, so a session's card
//     stops flagging "needs you" for a repair whose moment has passed, and the
//     agent is told rather than waiting forever for an approval.
//   - Executions whose runner stopped heartbeating (or, for a runner without
//     heartbeats, that outlived their timeout from the claim) are failed, because
//     no report is coming (a crashed runner, an evicted pod), and so are runs no
//     runner claimed within claimWindow. A row stuck in 'running' would also
//     wedge the one-run-at-a-time guard.
//
// It runs one sweep on boot — catching everything that lapsed while the gateway
// was down — then ticks. Returns when ctx is cancelled. Start it in its own goroutine.
//
// Single-writer: both sweeps are guarded
// UPDATEs, so a second replica racing the same row would at worst duplicate a
// notification, never double-spend a grant.
func (d *Decider) RunSweeper(ctx context.Context, log *slog.Logger) {
	if log == nil {
		log = slog.Default()
	}
	d.sweep(ctx, log)

	ticker := time.NewTicker(sweepInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			d.sweep(ctx, log)
		}
	}
}

// sweep performs one pass. Each session whose run lapsed is told, because the
// agent's next move depends on it: an expired grant means re-propose, a failed
// run means read the log before touching anything.
func (d *Decider) sweep(ctx context.Context, log *slog.Logger) {
	expired, err := d.store.ExpireStale(ctx)
	if err != nil {
		log.Error("run sweeper: expire stale failed", "err", err)
	}
	for _, run := range expired {
		log.Info("run expired", "run", run.ID, "vessel", run.VesselName, "status", run.Status)
		d.NotifyExpired(ctx, run)
	}

	if d.Pods != nil {
		d.failUnlaunched(ctx, log)
	}

	stuck, err := d.store.FailStuck(ctx, stuckGrace, runspec.HeartbeatGraceSeconds*time.Second, claimWindow)
	if err != nil {
		log.Error("run sweeper: fail stuck failed", "err", err)
	}
	for _, run := range stuck {
		if run.ClaimedAt == nil {
			log.Warn("run failed: no runner claimed it", "run", run.ID, "vessel", run.VesselName,
				"claimWindow", claimWindow)
		} else {
			log.Warn("run failed without a completion report", "run", run.ID, "vessel", run.VesselName,
				"timeoutSeconds", run.TimeoutSeconds)
		}
		ending := EndedUnreported
		if run.ClaimedAt == nil {
			ending = EndedBeforeScript
		}
		d.NotifyFinished(ctx, run, ending)
	}
}

// failUnlaunched fails the executions started for a vessel's runner sidecar, which pod mode lets no
// sidecar claim: a run started before the switch, or by a replica still in sidecar mode.
func (d *Decider) failUnlaunched(ctx context.Context, log *slog.Logger) {
	orphans, err := d.store.FailUnlaunched(ctx)
	if err != nil {
		log.Error("run sweeper: fail unlaunched failed", "err", err)
	}
	for _, run := range orphans {
		log.Warn("run failed: started for a runner sidecar, which pod mode no longer runs", "run", run.ID,
			"vessel", run.VesselName)
		d.refunded(ctx, run, "it was started for the session's runner sidecar, and runs now execute in pods "+
			"of their own", true)
	}
}

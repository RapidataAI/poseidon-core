// Package leader runs work on exactly one gateway replica at a time, elected over a
// coordination.k8s.io Lease in the gateway's namespace.
package leader

import (
	"context"
	"log/slog"
	"sync"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/tools/leaderelection"
	"k8s.io/client-go/tools/leaderelection/resourcelock"
)

var (
	leaseDuration = 15 * time.Second
	renewDeadline = 10 * time.Second
	retryPeriod   = 2 * time.Second
)

// Run campaigns as id for lease name until ctx ends, calling work with a context that ends
// when id stops leading. On voluntary cancellation it cancels work and waits for it to drain
// before releasing the lease so the next leader does not overlap with draining workers.
func Run(ctx context.Context, client kubernetes.Interface, namespace, name, id string, log *slog.Logger,
	work func(ctx context.Context),
) {
	lock := &resourcelock.LeaseLock{
		LeaseMeta:  metav1.ObjectMeta{Namespace: namespace, Name: name},
		Client:     client.CoordinationV1(),
		LockConfig: resourcelock.ResourceLockConfig{Identity: id},
	}
	log = log.With("lease", name, "identity", id)
	for ctx.Err() == nil {
		leaseCtx, cancelLease := context.WithCancel(context.Background())
		var (
			mu         sync.Mutex
			stopping   bool
			workCancel context.CancelFunc
			workDone   chan struct{}
		)
		go func() {
			select {
			case <-ctx.Done():
				mu.Lock()
				stopping = true
				cancel, done := workCancel, workDone
				mu.Unlock()
				if cancel != nil {
					cancel()
				}
				if done != nil {
					timer := time.NewTimer(renewDeadline)
					select {
					case <-done:
						timer.Stop()
					case <-timer.C:
						log.Warn("leader: timed out waiting for workers to drain before releasing lease")
					}
				}
				cancelLease()
			case <-leaseCtx.Done():
			}
		}()
		leaderelection.RunOrDie(leaseCtx, leaderelection.LeaderElectionConfig{
			Lock:            lock,
			LeaseDuration:   leaseDuration,
			RenewDeadline:   renewDeadline,
			RetryPeriod:     retryPeriod,
			ReleaseOnCancel: true,
			Name:            name,
			Callbacks: leaderelection.LeaderCallbacks{
				OnStartedLeading: func(lctx context.Context) {
					mu.Lock()
					if stopping || ctx.Err() != nil {
						mu.Unlock()
						cancelLease()
						return
					}
					wctx, cancel := context.WithCancel(lctx)
					done := make(chan struct{})
					workCancel = cancel
					workDone = done
					mu.Unlock()
					log.Info("leader: acquired lease; starting workers")
					defer close(done)
					defer cancel()
					work(wctx)
				},
				OnStoppedLeading: func() {
					mu.Lock()
					cancel := workCancel
					mu.Unlock()
					if cancel != nil {
						cancel()
					}
					log.Info("leader: lost lease; workers stopped")
				},
			},
		})
		cancelLease()
	}
}

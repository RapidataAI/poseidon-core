package leader

import (
	"context"
	"log/slog"
	"sync"
	"testing"
	"time"

	"k8s.io/client-go/kubernetes/fake"
)

func TestOneLeaderAtATimeAndHandoverOnCancel(t *testing.T) {
	leaseDuration, renewDeadline, retryPeriod = 2*time.Second, time.Second, 100*time.Millisecond
	client := fake.NewClientset()

	started := make(chan string, 4)
	work := func(id string) func(context.Context) {
		return func(ctx context.Context) {
			started <- id
			<-ctx.Done()
		}
	}

	ctxs := map[string]context.CancelFunc{}
	var wg sync.WaitGroup
	for _, id := range []string{"a", "b"} {
		ctx, cancel := context.WithCancel(context.Background())
		ctxs[id] = cancel
		wg.Go(func() { Run(ctx, client, "ns", "workers", id, slog.Default(), work(id)) })
	}

	first := waitStarted(t, started)
	select {
	case id := <-started:
		t.Fatalf("%q started workers while %q held the lease", id, first)
	case <-time.After(10 * retryPeriod):
	}
	ctxs[first]()
	second := waitStarted(t, started)
	if second == first {
		t.Fatalf("lease went back to %q after it was cancelled", first)
	}
	ctxs[second]()
	wg.Wait()
}

func waitStarted(t *testing.T, started <-chan string) string {
	t.Helper()
	select {
	case id := <-started:
		return id
	case <-time.After(5 * time.Second):
		t.Fatal("no replica took the lease")
		return ""
	}
}

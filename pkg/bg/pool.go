// Package bg runs fire-and-forget background work spawned from request
// handlers, with two guarantees a bare `go func()` doesn't give:
//
//   - bounded fan-out: a burst of inbound requests can't spawn unbounded
//     goroutines (or, downstream, unbounded Vessel pods). Concurrency is capped,
//     and a hard in-flight ceiling drops excess work with a log rather than
//     growing without bound.
//   - panic isolation: a panic in one task is recovered and logged instead of
//     crashing the whole gateway process.
package bg

import (
	"log/slog"
	"runtime/debug"
	"sync/atomic"
)

// Pool bounds and supervises background tasks. Construct with New.
type Pool struct {
	name        string
	slots       chan struct{} // concurrency limiter: cap == max concurrent tasks
	inFlight    atomic.Int64  // queued + running
	maxInFlight int64
}

// New returns a Pool that runs at most maxConcurrent tasks at once and holds at
// most maxInFlight tasks total (running + waiting for a slot). maxInFlight
// should be comfortably larger than maxConcurrent; it's a backstop against
// pathological bursts, not a steady-state limit. Both are clamped to >= 1.
func New(name string, maxConcurrent, maxInFlight int) *Pool {
	if maxConcurrent < 1 {
		maxConcurrent = 1
	}
	if maxInFlight < maxConcurrent {
		maxInFlight = maxConcurrent
	}
	return &Pool{
		name:        name,
		slots:       make(chan struct{}, maxConcurrent),
		maxInFlight: int64(maxInFlight),
	}
}

// Go runs fn on a background goroutine and returns immediately. It returns
// false (running nothing) if the pool is already at its in-flight ceiling —
// the caller has already acknowledged the request, so the safe failure mode
// under overload is to shed load with a log rather than exhaust memory. label
// identifies the task in logs.
func (p *Pool) Go(label string, fn func()) bool {
	if p.inFlight.Add(1) > p.maxInFlight {
		p.inFlight.Add(-1)
		slog.Warn("background pool full, dropping task",
			"pool", p.name, "task", label, "maxInFlight", p.maxInFlight)
		return false
	}
	go func() {
		defer func() {
			p.inFlight.Add(-1)
			if r := recover(); r != nil {
				slog.Error("background task panicked",
					"pool", p.name, "task", label, "panic", r, "stack", string(debug.Stack()))
			}
		}()
		p.slots <- struct{}{}        // acquire a concurrency slot (waits if full)
		defer func() { <-p.slots }() // release
		fn()
	}()
	return true
}

// InFlight reports the current number of queued + running tasks (for tests /
// metrics).
func (p *Pool) InFlight() int64 { return p.inFlight.Load() }

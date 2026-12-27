package obs

import (
	"context"
	"sync/atomic"
	"time"
)

// RequestWork tallies the database work one request caused, across every goroutine it fans out to.
type RequestWork struct {
	sql         atomic.Int64
	acquireWait atomic.Int64
}

type requestWorkKey struct{}

// WithRequestWork starts a tally that every query run under the returned context adds to.
func WithRequestWork(ctx context.Context) (context.Context, *RequestWork) {
	w := &RequestWork{}
	return context.WithValue(ctx, requestWorkKey{}, w), w
}

// CountSQL adds one statement to ctx's tally; a context without one is ignored.
func CountSQL(ctx context.Context) {
	if w, ok := ctx.Value(requestWorkKey{}).(*RequestWork); ok {
		w.sql.Add(1)
	}
}

// AddAcquireWait adds d, the time spent waiting for a pool connection, to ctx's tally.
func AddAcquireWait(ctx context.Context, d time.Duration) {
	if w, ok := ctx.Value(requestWorkKey{}).(*RequestWork); ok {
		w.acquireWait.Add(int64(d))
	}
}

// SQLCalls is the number of statements run so far.
func (w *RequestWork) SQLCalls() int64 { return w.sql.Load() }

// AcquireWait is the summed pool acquisition time so far.
func (w *RequestWork) AcquireWait() time.Duration { return time.Duration(w.acquireWait.Load()) }

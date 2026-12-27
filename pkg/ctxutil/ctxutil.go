// Package ctxutil provides context helpers for boundary isolation.
package ctxutil

import (
	"context"
	"time"

	"go.opentelemetry.io/otel/trace"
)

type valueStrippedContext struct {
	parent  context.Context
	spanCtx context.Context
}

// WithoutValues returns a context preserving parent's deadline, cancellation, and plain-data
// trace SpanContext while dropping all attached values (such as httptrace.ClientTrace callbacks).
func WithoutValues(parent context.Context) context.Context {
	if parent == nil {
		parent = context.Background()
	}
	var spanCtx context.Context
	if sc := trace.SpanContextFromContext(parent); sc.IsValid() {
		spanCtx = trace.ContextWithSpanContext(context.Background(), sc)
	}
	return valueStrippedContext{parent: parent, spanCtx: spanCtx}
}

func (c valueStrippedContext) Deadline() (time.Time, bool) { return c.parent.Deadline() }
func (c valueStrippedContext) Done() <-chan struct{}       { return c.parent.Done() }
func (c valueStrippedContext) Err() error                  { return c.parent.Err() }
func (c valueStrippedContext) Value(key any) any {
	if c.spanCtx != nil {
		return c.spanCtx.Value(key)
	}
	return nil
}
func (c valueStrippedContext) AfterFunc(f func()) func() bool {
	return context.AfterFunc(c.parent, f)
}

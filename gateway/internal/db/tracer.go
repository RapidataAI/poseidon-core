package db

import (
	"context"
	"time"

	"github.com/exaring/otelpgx"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"

	"github.com/RapidataAI/poseidon-core/pkg/obs"
)

// Tracer is otelpgx's query tracer plus the request tally: each statement counts toward the
// calling request's obs.RequestWork, and each pool borrow records its wait.
type Tracer struct {
	*otelpgx.Tracer
	metrics *obs.GatewayMetrics
}

// NewTracer builds the pool's tracer; metrics may be nil.
func NewTracer(metrics *obs.GatewayMetrics) *Tracer {
	return &Tracer{Tracer: otelpgx.NewTracer(otelpgx.WithDisableAcquireTracer()), metrics: metrics}
}

var _ pgxpool.AcquireTracer = (*Tracer)(nil)

// TraceQueryStart counts the statement, then traces it.
func (t *Tracer) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	obs.CountSQL(ctx)
	return withSession(t.Tracer.TraceQueryStart(ctx, conn, data), conn)
}

// TraceBatchQuery counts each statement of a batch, then traces it.
func (t *Tracer) TraceBatchQuery(ctx context.Context, conn *pgx.Conn, data pgx.TraceBatchQueryData) {
	obs.CountSQL(ctx)
	t.Tracer.TraceBatchQuery(ctx, conn, data)
}

// TraceCopyFromStart counts a COPY, then traces it.
func (t *Tracer) TraceCopyFromStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceCopyFromStartData) context.Context {
	obs.CountSQL(ctx)
	return withSession(t.Tracer.TraceCopyFromStart(ctx, conn, data), conn)
}

// TraceBatchStart traces a batch, whose statements all run in one session.
func (t *Tracer) TraceBatchStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	return withSession(t.Tracer.TraceBatchStart(ctx, conn, data), conn)
}

// withSession names the server's session on the span: the server reports who holds a lock by that number alone.
func withSession(ctx context.Context, conn *pgx.Conn) context.Context {
	if conn != nil {
		trace.SpanFromContext(ctx).SetAttributes(attribute.Int64("postgresql.pid", int64(conn.PgConn().PID())))
	}
	return ctx
}

type acquireStartKey struct{}

// TraceAcquireStart notes when the borrow began; no span, see Open.
func (t *Tracer) TraceAcquireStart(ctx context.Context, _ *pgxpool.Pool, _ pgxpool.TraceAcquireStartData) context.Context {
	return context.WithValue(ctx, acquireStartKey{}, time.Now())
}

// TraceAcquireEnd records the borrow's wait.
func (t *Tracer) TraceAcquireEnd(ctx context.Context, _ *pgxpool.Pool, _ pgxpool.TraceAcquireEndData) {
	start, ok := ctx.Value(acquireStartKey{}).(time.Time)
	if !ok {
		return
	}
	d := time.Since(start)
	obs.AddAcquireWait(ctx, d)
	t.metrics.RecordPoolAcquire(ctx, d)
}

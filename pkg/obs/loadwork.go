package obs

import (
	"context"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
	semconv "go.opentelemetry.io/otel/semconv/v1.43.0"
	"go.opentelemetry.io/otel/trace"
)

// Instruments that say where a page-load request spends its time.
const (
	MetricFeedPhaseDuration   = "poseidon.feed.phase.duration"
	MetricRequestDBCalls      = "poseidon.http.db.calls"
	MetricDBPoolAcquire       = "poseidon.db.pool.acquire.duration"
	MetricDBPoolConnections   = "poseidon.db.pool.connections"
	MetricDBPoolMaxConnection = "poseidon.db.pool.max"
)

var (
	feeds      = closedEnum("sessions", "chats", "inbox", "navigation")
	feedPhases = closedEnum("vessels", "membership", "lister", "work", "lineage", "overlays", "chats", "encode")
)

// PoolStats is one reading of the database pool.
type PoolStats struct{ Acquired, Idle, Constructing, Max int64 }

type loadInstruments struct {
	feedPhase      metric.Float64Histogram
	requestDBCalls metric.Int64Histogram
	poolAcquire    metric.Float64Histogram
	meter          metric.Meter
}

func newLoadInstruments(meter metric.Meter) (loadInstruments, error) {
	l := loadInstruments{meter: meter}
	var err error
	if l.feedPhase, err = meter.Float64Histogram(MetricFeedPhaseDuration, metric.WithUnit("s"),
		metric.WithDescription("Time a list read spends in each phase, by feed and phase")); err != nil {
		return l, err
	}
	if l.requestDBCalls, err = meter.Int64Histogram(MetricRequestDBCalls,
		metric.WithDescription("SQL statements one request ran, by route")); err != nil {
		return l, err
	}
	l.poolAcquire, err = meter.Float64Histogram(MetricDBPoolAcquire, metric.WithUnit("s"),
		metric.WithDescription("Time a query waited to borrow a pool connection"))
	return l, err
}

// FeedPhase opens a feed.<phase> span and, when the returned func runs, records the phase's duration.
func (m *GatewayMetrics) FeedPhase(ctx context.Context, feed, phase string) (context.Context, func()) {
	feed, phase = feeds.clamp(feed), feedPhases.clamp(phase)
	ctx, span := otel.Tracer(ScopeGateway).Start(ctx, "feed."+phase,
		trace.WithAttributes(attribute.String("poseidon.feed", feed)))
	start := time.Now()
	return ctx, func() {
		span.End()
		if m != nil {
			m.load.feedPhase.Record(ctx, time.Since(start).Seconds(), metric.WithAttributes(
				attribute.String("feed", feed), attribute.String("phase", phase)))
		}
	}
}

// RecordRequestWork records one request's SQL count under route, its mux pattern, and puts
// the count and pool wait on the request's server span.
func (m *GatewayMetrics) RecordRequestWork(ctx context.Context, route string, w *RequestWork) {
	if span := trace.SpanFromContext(ctx); span.IsRecording() {
		span.SetAttributes(attribute.Int64("poseidon.db.calls", w.SQLCalls()),
			attribute.Float64("poseidon.db.acquire.wait_ms", float64(w.AcquireWait().Microseconds())/1000))
	}
	if m == nil {
		return
	}
	m.load.requestDBCalls.Record(ctx, w.SQLCalls(), metric.WithAttributes(semconv.HTTPRoute(route)))
}

// RecordPoolAcquire records one connection borrow's wait.
func (m *GatewayMetrics) RecordPoolAcquire(ctx context.Context, d time.Duration) {
	if m == nil {
		return
	}
	m.load.poolAcquire.Record(ctx, d.Seconds())
}

var poolStates = closedEnum("acquired", "idle", "constructing")

// ObservePool reports the pool's occupancy and capacity each export cycle.
func (m *GatewayMetrics) ObservePool(stat func() PoolStats) error {
	if m == nil {
		return nil
	}
	conns, err := m.load.meter.Int64ObservableGauge(MetricDBPoolConnections,
		metric.WithDescription("Database pool connections, by state"))
	if err != nil {
		return err
	}
	maxConns, err := m.load.meter.Int64ObservableGauge(MetricDBPoolMaxConnection,
		metric.WithDescription("Database pool capacity"))
	if err != nil {
		return err
	}
	_, err = m.load.meter.RegisterCallback(func(_ context.Context, o metric.Observer) error {
		s := stat()
		for state, n := range map[string]int64{"acquired": s.Acquired, "idle": s.Idle, "constructing": s.Constructing} {
			o.ObserveInt64(conns, n, metric.WithAttributes(attribute.String("state", poolStates.clamp(state))))
		}
		o.ObserveInt64(maxConns, s.Max)
		return nil
	}, conns, maxConns)
	return err
}

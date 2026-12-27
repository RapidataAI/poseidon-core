package obs

import (
	"context"
	"fmt"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"

	prombridge "go.opentelemetry.io/contrib/bridges/prometheus"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/exporters/otlp/otlpmetric/otlpmetricgrpc"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/metric/noop"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"

	"github.com/prometheus/client_golang/prometheus"
)

// Metrics environment variables. The names are shared with the Helm chart
// (values under `observability.*`), so treat them as a deploy-time contract.
const (
	// MetricsEnabledEnv turns the meter provider on or off. Off means a no-op
	// meter: instruments exist but record nothing and allocate nothing.
	MetricsEnabledEnv = "POSEIDON_METRICS_ENABLED"
	// OTLPEndpointEnv is the standard OTel exporter target. Unset or empty means
	// no exporter, so a binary run outside the chart never pushes to production.
	OTLPEndpointEnv = "OTEL_EXPORTER_OTLP_ENDPOINT"
	// MetricIntervalEnv is how often accumulated state is pushed to the
	// collector. It bounds a Grafana panel's staleness, not any measurement's
	// resolution. Accepts a Go duration ("60s") or, per the OTel spec, a bare
	// integer of milliseconds.
	MetricIntervalEnv = "OTEL_METRIC_EXPORT_INTERVAL"
	// ResourceAttributesEnv is the standard OTel resource variable the SDK reads
	// on its own (resource.WithFromEnv). It is named here because the gateway
	// also hands its value to the dashboard's browser SDK, so the frontend's
	// spans carry the same service.namespace / deployment.environment /
	// service.version as every Go binary's — one Helm value, one contract.
	ResourceAttributesEnv = "OTEL_RESOURCE_ATTRIBUTES"
)

const defaultExportInterval = 60 * time.Second

// Instrumentation scope names, one per binary. These MUST be Go module paths:
// a shared collector may route other scope names (a company prefix) into
// business tables silently, with no error anywhere. newMeter enforces the rule at construction.
const (
	ScopeOperator = "github.com/RapidataAI/poseidon-core/operator"
	ScopeGateway  = "github.com/RapidataAI/poseidon-core/gateway"
)

var moduleScopePattern = regexp.MustCompile(`^[a-z0-9-]+(\.[a-z0-9-]+)+/`)

// newMeter returns the scope's meter, refusing a name that is not a Go module path.
func newMeter(provider metric.MeterProvider, scope string) (metric.Meter, error) {
	if !moduleScopePattern.MatchString(scope) {
		return nil, fmt.Errorf("meter scope %q is not a Go module path and may be routed to business tables", scope)
	}
	return provider.Meter(scope), nil
}

// MetricsHandle is what SetupMetrics hands back: the provider to build
// instruments on, whether it is a real SDK (Enabled) or a no-op, and the
// shutdown that flushes the final batch.
type MetricsHandle struct {
	Provider metric.MeterProvider
	Enabled  bool
	shutdown func(context.Context) error
}

// Shutdown flushes and stops the provider. Safe on a disabled handle.
func (h *MetricsHandle) Shutdown(ctx context.Context) error {
	if h == nil || h.shutdown == nil {
		return nil
	}
	return h.shutdown(ctx)
}

type metricsConfig struct {
	gatherers []prometheus.Gatherer
}

// MetricsOption configures SetupMetrics.
type MetricsOption func(*metricsConfig)

// WithPrometheusBridge attaches an existing Prometheus registry as a metric
// producer, so everything already computed into it (controller-runtime's
// reconcile and workqueue families) is pushed over the same OTLP connection —
// no scrape endpoint required.
func WithPrometheusBridge(g prometheus.Gatherer) MetricsOption {
	return func(c *metricsConfig) { c.gatherers = append(c.gatherers, g) }
}

// SetupMetrics builds the process-wide MeterProvider: periodic OTLP/gRPC push
// to the shared collector, resource attributes from OTEL_RESOURCE_ATTRIBUTES,
// and the explicit histogram bucket views for Poseidon's duration instruments.
//
// Telemetry is never on the request path: recording an instrument only updates
// in-process accumulators, and the periodic reader exports on its own goroutine
// with a bounded timeout — a collector outage drops batches, it never blocks or
// fails a request.
//
// Two ways to get a no-op provider (both zero-allocation on the record path):
// POSEIDON_METRICS_ENABLED=false, or OTEL_EXPORTER_OTLP_ENDPOINT unset or empty.
func SetupMetrics(ctx context.Context, service string, opts ...MetricsOption) (*MetricsHandle, error) {
	var cfg metricsConfig
	for _, o := range opts {
		o(&cfg)
	}

	if !metricsEnabled() || !otlpEndpointConfigured() {
		return &MetricsHandle{Provider: noop.NewMeterProvider()}, nil
	}

	// The exporter reads the endpoint itself, including the http:// scheme that
	// selects an insecure gRPC connection.
	exporter, err := otlpmetricgrpc.New(ctx)
	if err != nil {
		return nil, fmt.Errorf("building OTLP metric exporter: %w", err)
	}

	readerOpts := []sdkmetric.PeriodicReaderOption{
		sdkmetric.WithInterval(exportInterval()),
	}
	for _, g := range cfg.gatherers {
		readerOpts = append(readerOpts, sdkmetric.WithProducer(prombridge.NewMetricProducer(prombridge.WithGatherer(g))))
	}

	res, err := otelResource(ctx, service)
	if err != nil {
		return nil, err
	}

	provider := sdkmetric.NewMeterProvider(
		sdkmetric.WithResource(res),
		sdkmetric.WithReader(sdkmetric.NewPeriodicReader(exporter, readerOpts...)),
		sdkmetric.WithView(bucketViews()...),
	)
	otel.SetMeterProvider(provider)
	return &MetricsHandle{Provider: provider, Enabled: true, shutdown: provider.Shutdown}, nil
}

func metricsEnabled() bool {
	return envBoolDefaultTrue(MetricsEnabledEnv)
}

func otlpEndpointConfigured() bool {
	return strings.TrimSpace(os.Getenv(OTLPEndpointEnv)) != ""
}

// envBoolDefaultTrue reads an on-by-default toggle. Unset means on, and so does
// an unparseable value: a typo in a Helm value must not silence telemetry.
func envBoolDefaultTrue(name string) bool {
	v := strings.TrimSpace(os.Getenv(name))
	if v == "" {
		return true
	}
	enabled, err := strconv.ParseBool(v)
	if err != nil {
		return true
	}
	return enabled
}

// exportInterval resolves OTEL_METRIC_EXPORT_INTERVAL: bare milliseconds, as the SDK (which also reads
// it) requires and the chart writes, or a Go duration from a hand-set environment.
func exportInterval() time.Duration {
	v := strings.TrimSpace(os.Getenv(MetricIntervalEnv))
	if v == "" {
		return defaultExportInterval
	}
	if d, err := time.ParseDuration(v); err == nil && d > 0 {
		return d
	}
	if ms, err := strconv.Atoi(v); err == nil && ms > 0 {
		return time.Duration(ms) * time.Millisecond
	}
	return defaultExportInterval
}

// bucketViews carries the explicit histogram boundaries. Every duration
// instrument here records SECONDS, so the SDK default boundaries
// ([0, 5, 10, …, 10000], designed for milliseconds) are wrong for all of them —
// just in two different directions. For vessel startup everything past 10s
// lands in +Inf, exactly where most startups live. For the client latencies
// (external calls avg ~0.25s, pgx sub-millisecond) every observation lands in
// the FIRST bucket, so bucket percentiles are meaningless. Only
// http.server.request.duration needs no view: otelhttp ships its own
// seconds-scale bucket advice.
func bucketViews() []sdkmetric.View {
	explicit := func(name string, bounds ...float64) sdkmetric.View {
		return sdkmetric.NewView(
			sdkmetric.Instrument{Name: name},
			sdkmetric.Stream{Aggregation: sdkmetric.AggregationExplicitBucketHistogram{Boundaries: bounds}},
		)
	}
	return []sdkmetric.View{
		explicit(MetricVesselStartupDuration, 1, 2, 5, 7.5, 10, 15, 20, 30, 45, 60, 90, 120, 180, 300),
		explicit(MetricVesselRetentionAge, 1, 2, 3, 5, 7, 10, 12, 14),
		explicit(MetricExternalCallDuration, 0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10),
		explicit(MetricModuleHookDuration, 0.001, 0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 2, 5),
		explicit(MetricFeedPhaseDuration, 0.001, 0.0025, 0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 2.5),
		explicit(MetricRequestDBCalls, 1, 2, 3, 5, 8, 12, 16, 24, 32, 48, 64, 128, 256),
		explicit(MetricDBPoolAcquire, 0.0001, 0.0005, 0.001, 0.0025, 0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1),
		// Sub-millisecond resolution at the low end: a healthy pgx call is
		// ~0.7ms, and the interesting regressions start well under 5ms.
		explicit(MetricDBClientOpDuration, 0.0005, 0.001, 0.0025, 0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10),
	}
}

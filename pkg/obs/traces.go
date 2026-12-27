package obs

import (
	"context"
	"fmt"
	"strings"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracegrpc"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/sdk/resource"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/trace"
	"go.opentelemetry.io/otel/trace/noop"
)

// TracesEnabledEnv turns the tracer provider on or off. Off means a no-op
// tracer: spans are still "started" by the instrumentation, but they record
// nothing and allocate nothing. Shared with the chart value
// `observability.traces.enabled`, so treat it as a deploy-time contract.
const TracesEnabledEnv = "POSEIDON_TRACES_ENABLED"

// Span queue sizing. The queue is what makes export fire-and-forget: a full
// queue drops spans (counted by the SDK, warned about by the error handler)
// rather than blocking whatever produced them. 2048 spans at Poseidon's volume
// is several minutes of head-room, which outlasts a collector restart.
const (
	spanQueueSize     = 2048
	spanBatchSize     = 512
	spanBatchTimeout  = 5 * time.Second
	spanExportTimeout = 10 * time.Second
)

// traceContextPropagator is the W3C propagator used for the Vessel CR's
// traceparent annotation. Deliberately a concrete value rather than
// otel.GetTextMapPropagator(): the annotation is a stored, cross-process
// contract read by a different binary minutes later, so its format must not
// depend on whether a global has been installed yet.
var traceContextPropagator = propagation.TraceContext{}

// TracesHandle is what SetupTraces hands back: the provider to build tracers
// on, whether it is a real SDK (Enabled) or a no-op, and the shutdown that
// flushes whatever is still queued.
type TracesHandle struct {
	Provider trace.TracerProvider
	Enabled  bool
	shutdown func(context.Context) error
}

// Shutdown flushes and stops the provider. Safe on a disabled handle.
func (h *TracesHandle) Shutdown(ctx context.Context) error {
	if h == nil || h.shutdown == nil {
		return nil
	}
	return h.shutdown(ctx)
}

// SetupTraces builds the process-wide TracerProvider: OTLP/gRPC to the same
// collector metrics go to, a batch processor with a bounded queue, and the W3C
// propagator that carries trace context to every peer.
//
// Telemetry is never on the request path. Ending a span only enqueues it; the
// batch processor exports on its own goroutine with a bounded timeout, so a
// collector outage costs dropped spans and a warning — never a slow or failed
// request.
//
// Two ways to get a no-op provider: POSEIDON_TRACES_ENABLED=false, or
// OTEL_EXPORTER_OTLP_ENDPOINT unset or empty (shared with metrics).
//
// The propagator is installed either way. Extracting an incoming traceparent
// costs nothing, and doing it even while disabled keeps a request's trace ids on
// this process's log lines and on the next hop's spans.
func SetupTraces(ctx context.Context, service string) (*TracesHandle, error) {
	otel.SetTextMapPropagator(propagation.NewCompositeTextMapPropagator(
		traceContextPropagator, propagation.Baggage{},
	))

	if !tracesEnabled() || !otlpEndpointConfigured() {
		return &TracesHandle{Provider: noop.NewTracerProvider()}, nil
	}

	// The exporter reads the endpoint itself, including the http:// scheme that
	// selects an insecure gRPC connection.
	exporter, err := otlptracegrpc.New(ctx)
	if err != nil {
		return nil, fmt.Errorf("building OTLP trace exporter: %w", err)
	}

	res, err := otelResource(ctx, service)
	if err != nil {
		return nil, err
	}

	provider := sdktrace.NewTracerProvider(
		sdktrace.WithResource(res),
		// Everything is sampled except what a handler explicitly suppresses; see
		// suppress.go. There is no ratio sampling anywhere in Poseidon — the
		// volume control is "which requests are worth a span at all", decided per
		// route, not "which 10% of them".
		sdktrace.WithSampler(suppressingSampler{sdktrace.ParentBased(sdktrace.AlwaysSample())}),
		// Lets one span take ids decided before it was started — how a vessel's
		// startup span adopts the phase spans that were emitted, across several
		// reconcile passes, while it was still running. See startuptrace.go.
		sdktrace.WithIDGenerator(startupIDGenerator{}),
		// The filter wraps the batcher rather than replacing an exporter option:
		// a span is only known to be a client's abandonment once it has ended.
		sdktrace.WithSpanProcessor(DropClientGoneSpans(
			sdktrace.NewBatchSpanProcessor(exporter,
				sdktrace.WithMaxQueueSize(spanQueueSize),
				sdktrace.WithMaxExportBatchSize(spanBatchSize),
				sdktrace.WithBatchTimeout(spanBatchTimeout),
				sdktrace.WithExportTimeout(spanExportTimeout),
			),
		)),
	)
	otel.SetTracerProvider(provider)
	return &TracesHandle{Provider: provider, Enabled: true, shutdown: provider.Shutdown}, nil
}

func tracesEnabled() bool {
	return envBoolDefaultTrue(TracesEnabledEnv)
}

// newTracer returns the scope's tracer, refusing a name that is not a Go module path — the
// same rule newMeter enforces, for the same reason.
func newTracer(provider trace.TracerProvider, scope string) (trace.Tracer, error) {
	if !moduleScopePattern.MatchString(scope) {
		return nil, fmt.Errorf("tracer scope %q is not a Go module path and may be routed to business tables", scope)
	}
	return provider.Tracer(scope), nil
}

// otelResource builds the resource both providers publish: everything from
// OTEL_RESOURCE_ATTRIBUTES plus the service name, which wins over the env var
// because backends key traces and logs by it, and it must
// match what the logs say.
func otelResource(ctx context.Context, service string) (*resource.Resource, error) {
	res, err := resource.New(ctx,
		resource.WithFromEnv(),
		resource.WithAttributes(attribute.String("service.name", service)),
	)
	if err != nil {
		return nil, fmt.Errorf("building resource: %w", err)
	}
	return res, nil
}

// Traceparent renders ctx's active span as a W3C traceparent header value, or
// "" when there is no valid span. This is what the gateway stamps onto a Vessel
// CR so the operator's startup span — running in another process, minutes
// later — can link back to the request that asked for the vessel.
func Traceparent(ctx context.Context) string {
	carrier := propagation.MapCarrier{}
	traceContextPropagator.Inject(ctx, carrier)
	return carrier.Get("traceparent")
}

// DetachedTraceContext returns a background context carrying only parent's trace
// context — no cancellation, no deadline, and none of parent's other values.
//
// The webhook handlers answer chat channels and GitHub immediately and do the real
// work on a pool goroutine that must outlive the response, so they cannot pass
// the request context down. Passing context.Background() instead severs the
// trace, which loses exactly the span that matters: the vessel those handoffs go
// on to create. This keeps the thread of the trace and nothing else — notably not
// the request's cancellation, which is the reason the handoff exists.
//
// Compute it BEFORE the goroutine starts. Reading r.Context() inside one is a use
// of the request after its handler returned.
func DetachedTraceContext(parent context.Context) context.Context {
	return trace.ContextWithSpanContext(context.Background(), trace.SpanContextFromContext(parent))
}

// LinkFromTraceparent turns a stored traceparent back into a span link. An
// empty or malformed value yields the zero Link, which SpanLinks drops.
func LinkFromTraceparent(traceparent string) trace.Link {
	if strings.TrimSpace(traceparent) == "" {
		return trace.Link{}
	}
	extracted := traceContextPropagator.Extract(context.Background(),
		propagation.MapCarrier{"traceparent": traceparent})
	sc := trace.SpanContextFromContext(extracted)
	if !sc.IsValid() {
		return trace.Link{}
	}
	return trace.Link{SpanContext: sc}
}

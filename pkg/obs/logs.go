package obs

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"strings"
	"time"

	"go.opentelemetry.io/contrib/bridges/otelslog"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/exporters/otlp/otlplog/otlploggrpc"
	sdklog "go.opentelemetry.io/otel/sdk/log"
	"go.opentelemetry.io/otel/sdk/resource"
	"go.opentelemetry.io/otel/trace"
)

// LogsEnabledEnv turns OTLP log export on or off. Shared with the chart value `observability.logs.enabled`.
const LogsEnabledEnv = "POSEIDON_LOGS_ENABLED"

// LogConsoleEnv=false drops stdout JSON while OTLP export is on (`observability.logs.console`).
// Without an export there is no other sink, so stdout stays.
const LogConsoleEnv = "POSEIDON_LOG_CONSOLE"

// logScope is the instrumentation scope of every exported record.
const logScope = "github.com/RapidataAI/poseidon-core/pkg/obs"

const (
	logQueueSize     = 8192
	logBatchSize     = 512
	logExportTimeout = 10 * time.Second
)

// LogsHandle is what SetupLogs hands back.
type LogsHandle struct {
	Enabled  bool
	shutdown func(context.Context) error
}

// Shutdown flushes what is still queued. Safe on a disabled handle.
func (h *LogsHandle) Shutdown(ctx context.Context) error {
	if h == nil || h.shutdown == nil {
		return nil
	}
	return h.shutdown(ctx)
}

// LogsOption adjusts SetupLogs for a process that does not get the chart's OTEL_* environment.
type LogsOption func(*logsConfig)

type logsConfig struct {
	endpoint string
	exporter []otlploggrpc.Option
	attrs    []attribute.KeyValue
}

// WithLogsEndpoint exports to endpoint instead of OTEL_EXPORTER_OTLP_ENDPOINT; empty keeps export off.
func WithLogsEndpoint(endpoint string) LogsOption {
	return func(c *logsConfig) {
		c.endpoint = strings.TrimSpace(endpoint)
		if strings.Contains(c.endpoint, "://") {
			c.exporter = []otlploggrpc.Option{otlploggrpc.WithEndpointURL(c.endpoint)}
		} else {
			c.exporter = []otlploggrpc.Option{otlploggrpc.WithEndpoint(c.endpoint), otlploggrpc.WithInsecure()}
		}
	}
}

// WithLogsAttributes adds resource attributes to every exported record.
func WithLogsAttributes(attrs ...attribute.KeyValue) LogsOption {
	return func(c *logsConfig) { c.attrs = append(c.attrs, attrs...) }
}

// SetupLogs installs the global LoggerProvider every Logger already forwards to, pushing OTLP/gRPC
// to the collector metrics and traces go to. Off (no provider) when POSEIDON_LOGS_ENABLED=false or
// no endpoint is configured.
func SetupLogs(ctx context.Context, service string, opts ...LogsOption) (*LogsHandle, error) {
	cfg := logsConfig{endpoint: strings.TrimSpace(os.Getenv(OTLPEndpointEnv))}
	for _, o := range opts {
		o(&cfg)
	}
	if !logsEnabled() || cfg.endpoint == "" {
		return &LogsHandle{}, nil
	}

	exporter, err := otlploggrpc.New(ctx, cfg.exporter...)
	if err != nil {
		return nil, fmt.Errorf("building OTLP log exporter: %w", err)
	}
	res, err := otelResource(ctx, service)
	if err != nil {
		return nil, err
	}
	if len(cfg.attrs) > 0 {
		if res, err = resource.Merge(res, resource.NewSchemaless(cfg.attrs...)); err != nil {
			return nil, fmt.Errorf("building resource: %w", err)
		}
	}
	provider := sdklog.NewLoggerProvider(
		sdklog.WithResource(res),
		sdklog.WithProcessor(sdklog.NewBatchProcessor(exporter,
			sdklog.WithMaxQueueSize(logQueueSize),
			sdklog.WithExportMaxBatchSize(logBatchSize),
			sdklog.WithExportTimeout(logExportTimeout),
		)),
	)
	otel.SetLoggerProvider(provider)
	return &LogsHandle{Enabled: true, shutdown: provider.Shutdown}, nil
}

func logsEnabled() bool {
	return envBoolDefaultTrue(LogsEnabledEnv)
}

func consoleEnabled() bool {
	return envBoolDefaultTrue(LogConsoleEnv) || !logsEnabled() || !otlpEndpointConfigured()
}

// OTLPHandler is a handler that only exports, for a process whose stdout is not its own log.
func OTLPHandler(level slog.Leveler) slog.Handler {
	return newOTLPHandler(level)
}

// newOTLPHandler forwards records to the global LoggerProvider, which is a no-op until SetupLogs
// installs one, so a Logger built before setup starts exporting once it runs.
func newOTLPHandler(level slog.Leveler) slog.Handler {
	return &otlpHandler{next: otelslog.NewHandler(logScope), level: level}
}

// otlpHandler gates the bridge on the configured level and lifts trace_id/span_id values into
// the record's span context: the operator's logr API has no context, so its ids arrive as values.
type otlpHandler struct {
	next    slog.Handler
	level   slog.Leveler
	sc      trace.SpanContext
	grouped bool
}

func (h *otlpHandler) Enabled(ctx context.Context, l slog.Level) bool {
	return l >= h.level.Level() && h.next.Enabled(ctx, canonicalLevel(l))
}

func (h *otlpHandler) Handle(ctx context.Context, r slog.Record) error {
	sc := h.sc
	out := slog.NewRecord(r.Time, canonicalLevel(r.Level), r.Message, r.PC)
	r.Attrs(func(a slog.Attr) bool {
		if h.grouped || !liftTraceAttr(&sc, a) {
			out.AddAttrs(a)
		}
		return true
	})
	if sc.IsValid() && !trace.SpanContextFromContext(ctx).IsValid() {
		ctx = trace.ContextWithRemoteSpanContext(ctx, sc)
	}
	return h.next.Handle(ctx, out)
}

func (h *otlpHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	sc := h.sc
	kept := make([]slog.Attr, 0, len(attrs))
	for _, a := range attrs {
		if h.grouped || !liftTraceAttr(&sc, a) {
			kept = append(kept, a)
		}
	}
	return &otlpHandler{next: h.next.WithAttrs(kept), level: h.level, sc: sc, grouped: h.grouped}
}

func (h *otlpHandler) WithGroup(name string) slog.Handler {
	if name == "" {
		return h
	}
	return &otlpHandler{next: h.next.WithGroup(name), level: h.level, sc: h.sc, grouped: true}
}

// liftTraceAttr moves a top-level trace_id or span_id value into sc and reports whether it did.
func liftTraceAttr(sc *trace.SpanContext, a slog.Attr) bool {
	switch a.Key {
	case KeyTraceID:
		id, err := trace.TraceIDFromHex(a.Value.String())
		if err != nil {
			return false
		}
		*sc = sc.WithTraceID(id).WithTraceFlags(trace.FlagsSampled).WithRemote(true)
		return true
	case KeySpanID:
		id, err := trace.SpanIDFromHex(a.Value.String())
		if err != nil {
			return false
		}
		*sc = sc.WithSpanID(id).WithTraceFlags(trace.FlagsSampled).WithRemote(true)
		return true
	}
	return false
}

// canonicalLevel snaps a level onto the four slog names, so the logr bridge's V-levels export as
// DEBUG rather than "DEBUG+3".
func canonicalLevel(l slog.Level) slog.Level {
	switch {
	case l >= slog.LevelError:
		return slog.LevelError
	case l >= slog.LevelWarn:
		return slog.LevelWarn
	case l >= slog.LevelInfo:
		return slog.LevelInfo
	default:
		return slog.LevelDebug
	}
}

// fanoutHandler hands each record to every handler that wants it.
type fanoutHandler []slog.Handler

func (f fanoutHandler) Enabled(ctx context.Context, l slog.Level) bool {
	for _, h := range f {
		if h.Enabled(ctx, l) {
			return true
		}
	}
	return false
}

func (f fanoutHandler) Handle(ctx context.Context, r slog.Record) error {
	var err error
	for _, h := range f {
		if h.Enabled(ctx, r.Level) {
			err = errors.Join(err, h.Handle(ctx, r.Clone()))
		}
	}
	return err
}

func (f fanoutHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	out := make(fanoutHandler, len(f))
	for i, h := range f {
		out[i] = h.WithAttrs(attrs)
	}
	return out
}

func (f fanoutHandler) WithGroup(name string) slog.Handler {
	out := make(fanoutHandler, len(f))
	for i, h := range f {
		out[i] = h.WithGroup(name)
	}
	return out
}

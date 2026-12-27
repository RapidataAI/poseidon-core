package obs

import (
	"context"

	"github.com/go-logr/logr"
	"go.opentelemetry.io/otel/trace"
)

// The logr API has no context parameter: logger.Info(msg, kv...) carries none,
// so a slog.Handler reached through logr.FromSlogHandler is always called with
// context.Background() and traceHandler can never find a span through the
// bridge. Every controller-runtime log line therefore arrives with empty
// TraceId/SpanId columns no matter how many spans the reconcile emits.
//
// The way through is to carry the ids as logger VALUES instead of letting a
// handler derive them. The OTLP handler lifts trace_id and span_id values back
// into the record's span context (logs.go), and a stdout parser reads them by
// name, so a value and a handler-stamped attribute end up in the same columns.

// SpanLogAttrs renders a span context as the canonical log key/value pairs, in
// logr's variadic form. An invalid span context yields nothing, so a caller can
// pass it through unconditionally.
func SpanLogAttrs(sc trace.SpanContext) []any {
	if !sc.IsValid() {
		return nil
	}
	return []any{
		KeyTraceID, sc.TraceID().String(),
		KeySpanID, sc.SpanID().String(),
	}
}

// ContextWithSpanLogger returns ctx with sc's ids stamped onto the logr logger
// it carries, so every later logf.FromContext(ctx) line in that reconcile joins
// the span on an equality predicate.
//
// A ctx with no logger in it is returned unchanged: controller-runtime always
// puts one on a reconcile context, and inventing one here would produce lines
// nobody configured.
func ContextWithSpanLogger(ctx context.Context, sc trace.SpanContext) context.Context {
	attrs := SpanLogAttrs(sc)
	if len(attrs) == 0 {
		return ctx
	}
	logger, err := logr.FromContext(ctx)
	if err != nil {
		return ctx
	}
	return logr.NewContext(ctx, logger.WithValues(attrs...))
}

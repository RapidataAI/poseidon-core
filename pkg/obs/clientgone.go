package obs

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"strings"

	"go.opentelemetry.io/otel/codes"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/trace"
)

// StatusClientClosedRequest is nginx's 499 — the client closed the connection
// before the response was written. Go's net/http has no constant for it because
// it isn't in the RFCs, but it is the conventional way to record an outcome
// nobody was left to receive.
const StatusClientClosedRequest = 499

// ClientGone rewrites a 5xx into 499 when the request context was cancelled by
// the client, so a request the caller abandoned isn't reported as a server
// failure.
//
// A dashboard tab that navigates away mid-poll cancels its in-flight requests.
// The handler's next database call then returns context.Canceled, and a handler
// that maps "any error" to 500 — which is the right default for an error it
// can't classify — turns every one of those into an error span for a request
// that was never going to be read. The response code is what otelhttp derives
// the span status from, so correcting it here fixes the span, the
// http.server.request.duration series, and any alert built on either.
//
// It must sit INSIDE TracedHandler, so the code otelhttp observes is the
// rewritten one.
//
// Only context.Canceled qualifies. A context.DeadlineExceeded on a server
// request context comes from a deadline the server imposed, and a request the
// gateway itself timed out is a server failure that must keep reading as one.
func ClientGone(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		next.ServeHTTP(&clientGoneWriter{ResponseWriter: w, ctx: r.Context()}, r)
	})
}

// clientGoneWriter substitutes the status on the way through rather than after
// the fact: WriteHeader is the only point at which the code is still ours to
// change, and a handler that writes a body without calling it has already
// committed to 200.
type clientGoneWriter struct {
	http.ResponseWriter
	ctx     context.Context
	written bool
}

func (w *clientGoneWriter) WriteHeader(code int) {
	if !w.written {
		w.written = true
		if code >= http.StatusInternalServerError && errors.Is(w.ctx.Err(), context.Canceled) {
			code = StatusClientClosedRequest
		}
	}
	w.ResponseWriter.WriteHeader(code)
}

func (w *clientGoneWriter) Write(b []byte) (int, error) {
	w.written = true
	return w.ResponseWriter.Write(b)
}

// Flush keeps the SSE handlers working: they reach for the flusher with a direct
// w.(http.Flusher) assertion, which a wrapper that doesn't implement it would
// silently fail — leaving a live stream buffered until the response closed.
func (w *clientGoneWriter) Flush() {
	if f, ok := w.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

// Unwrap lets the http.ResponseController family reach the underlying writer for
// the capabilities this wrapper doesn't forward by hand.
func (w *clientGoneWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

// DropClientGoneSpans wraps next so a client span whose only failure is the
// caller's own cancellation is never exported.
func DropClientGoneSpans(next sdktrace.SpanProcessor) sdktrace.SpanProcessor {
	return clientGoneFilter{SpanProcessor: next}
}

// clientGoneFilter embeds the wrapped processor so every method but OnEnd
// passes straight through.
type clientGoneFilter struct {
	sdktrace.SpanProcessor
}

func (f clientGoneFilter) OnEnd(span sdktrace.ReadOnlySpan) {
	if clientGone(span) {
		return
	}
	f.SpanProcessor.OnEnd(span)
}

// clientGone matches the description because that is all a ReadOnlySpan keeps
// of the error, and Contains covers the wrappers pgx layers on.
func clientGone(span sdktrace.ReadOnlySpan) bool {
	if span == nil || span.SpanKind() != trace.SpanKindClient {
		return false
	}
	status := span.Status()
	return status.Code == codes.Error &&
		strings.Contains(status.Description, context.Canceled.Error())
}

// demoteClientGoneErrors logs an ERROR at INFO once its context was cancelled: the
// caller left, as ClientGone already reports for the request's own status.
func demoteClientGoneErrors(next slog.Handler) slog.Handler {
	return clientGoneLogs{Handler: next}
}

type clientGoneLogs struct {
	slog.Handler
}

func (h clientGoneLogs) Handle(ctx context.Context, r slog.Record) error {
	if r.Level >= slog.LevelError && errors.Is(ctx.Err(), context.Canceled) {
		r.Level = slog.LevelInfo
		if !h.Enabled(ctx, r.Level) {
			return nil
		}
	}
	return h.Handler.Handle(ctx, r)
}

func (h clientGoneLogs) WithAttrs(attrs []slog.Attr) slog.Handler {
	return clientGoneLogs{Handler: h.Handler.WithAttrs(attrs)}
}

func (h clientGoneLogs) WithGroup(name string) slog.Handler {
	return clientGoneLogs{Handler: h.Handler.WithGroup(name)}
}

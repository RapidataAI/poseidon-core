package obs

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"go.opentelemetry.io/otel/codes"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/trace"
)

// A handler that maps an unclassifiable error to 500 is right to do so, but when
// the error is the caller's own cancellation the outcome is not a server
// failure — and the status code is what otelhttp turns into the span status.
func TestClientGoneRewritesServerErrorForACancelledRequest(t *testing.T) {
	cases := []struct {
		name    string
		ctx     func(context.Context) (context.Context, context.CancelFunc)
		written int
		want    int
	}{
		{
			name:    "cancelled request reads as client-closed",
			ctx:     func(ctx context.Context) (context.Context, context.CancelFunc) { return context.WithCancel(ctx) },
			written: http.StatusInternalServerError,
			want:    StatusClientClosedRequest,
		},
		{
			name:    "live request keeps its server error",
			ctx:     func(ctx context.Context) (context.Context, context.CancelFunc) { return ctx, func() {} },
			written: http.StatusInternalServerError,
			want:    http.StatusInternalServerError,
		},
		{
			// A deadline on a server request context is one the gateway imposed;
			// timing a request out is a server failure and must keep reading as one.
			name: "server deadline keeps its server error",
			ctx: func(ctx context.Context) (context.Context, context.CancelFunc) {
				return context.WithDeadline(ctx, time.Unix(0, 0))
			},
			written: http.StatusInternalServerError,
			want:    http.StatusInternalServerError,
		},
		{
			name:    "a cancelled request that still succeeded is untouched",
			ctx:     func(ctx context.Context) (context.Context, context.CancelFunc) { return context.WithCancel(ctx) },
			written: http.StatusOK,
			want:    http.StatusOK,
		},
		{
			name:    "a cancelled request's 4xx is untouched",
			ctx:     func(ctx context.Context) (context.Context, context.CancelFunc) { return context.WithCancel(ctx) },
			written: http.StatusNotFound,
			want:    http.StatusNotFound,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "/api/users/avatar", nil)
			ctx, cancel := tc.ctx(req.Context())
			cancel()
			req = req.WithContext(ctx)

			rec := httptest.NewRecorder()
			ClientGone(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(tc.written)
			})).ServeHTTP(rec, req)

			if rec.Code != tc.want {
				t.Errorf("status = %d, want %d", rec.Code, tc.want)
			}
		})
	}
}

// The two SSE endpoints reach for the flusher with a direct type assertion, so a
// wrapper that drops http.Flusher would leave a live stream buffered.
func TestClientGonePreservesFlusher(t *testing.T) {
	var flushed bool
	ClientGone(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		f, ok := w.(http.Flusher)
		if !ok {
			t.Fatal("handler cannot reach http.Flusher through the wrapper")
		}
		f.Flush()
		flushed = true
	})).ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/api/chats/c1/stream", nil))

	if !flushed {
		t.Fatal("handler did not run")
	}
}

// recordingProcessor collects what reaches the exporter.
type recordingProcessor struct {
	ended []sdktrace.ReadOnlySpan
}

func (p *recordingProcessor) OnStart(context.Context, sdktrace.ReadWriteSpan) {}
func (p *recordingProcessor) OnEnd(s sdktrace.ReadOnlySpan)                   { p.ended = append(p.ended, s) }
func (p *recordingProcessor) Shutdown(context.Context) error                  { return nil }
func (p *recordingProcessor) ForceFlush(context.Context) error                { return nil }

// A span the caller cancelled is the child half of what ClientGone already
// fixes on the server span, and otelpgx/otelhttp record it as an error.
func TestDropClientGoneSpansKeepsEverythingButAbandonedClientSpans(t *testing.T) {
	cases := []struct {
		name   string
		kind   trace.SpanKind
		status func(trace.Span)
		want   bool
	}{
		{
			name:   "cancelled client span is dropped",
			kind:   trace.SpanKindClient,
			status: func(s trace.Span) { s.SetStatus(codes.Error, context.Canceled.Error()) },
			want:   false,
		},
		{
			name: "a wrapped cancellation is dropped too",
			kind: trace.SpanKindClient,
			status: func(s trace.Span) {
				s.SetStatus(codes.Error, "timeout: context already done: context canceled")
			},
			want: false,
		},
		{
			name:   "a real client failure is kept",
			kind:   trace.SpanKindClient,
			status: func(s trace.Span) { s.SetStatus(codes.Error, "connection refused") },
			want:   true,
		},
		{
			// A deadline is one this process imposed, not the caller hanging up.
			name:   "a client deadline is kept",
			kind:   trace.SpanKindClient,
			status: func(s trace.Span) { s.SetStatus(codes.Error, context.DeadlineExceeded.Error()) },
			want:   true,
		},
		{
			name:   "a cancelled server span is kept",
			kind:   trace.SpanKindServer,
			status: func(s trace.Span) { s.SetStatus(codes.Error, context.Canceled.Error()) },
			want:   true,
		},
		{
			name:   "a successful client span is kept",
			kind:   trace.SpanKindClient,
			status: func(trace.Span) {},
			want:   true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rec := &recordingProcessor{}
			tp := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(DropClientGoneSpans(rec)))
			_, span := tp.Tracer("test").Start(context.Background(), "op", trace.WithSpanKind(tc.kind))
			tc.status(span)
			span.End()
			if err := tp.ForceFlush(context.Background()); err != nil {
				t.Fatal(err)
			}

			if got := len(rec.ended) == 1; got != tc.want {
				t.Fatalf("exported %d spans, want exported=%v", len(rec.ended), tc.want)
			}
		})
	}
}

func TestLoggerDemotesErrorsOfACancelledContext(t *testing.T) {
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	expired, stop := context.WithDeadline(context.Background(), time.Unix(0, 0))
	defer stop()
	cases := []struct {
		name string
		ctx  context.Context
		want string
	}{
		{"cancelled context logs at info", cancelled, "INFO"},
		{"live context keeps its error", context.Background(), "ERROR"},
		{"server deadline keeps its error", expired, "ERROR"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			var buf bytes.Buffer
			loggerTo(&buf, "poseidon-test").ErrorContext(c.ctx, "sidebar: place chats failed", "error", c.ctx.Err())
			if got := decode(t, &buf)[KeySeverity]; got != c.want {
				t.Errorf("severity = %v, want %v", got, c.want)
			}
		})
	}
}

func TestLoggerDropsADemotedErrorBelowTheConfiguredLevel(t *testing.T) {
	t.Setenv(LevelEnv, "warn")
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	var buf bytes.Buffer
	loggerTo(&buf, "poseidon-test").ErrorContext(cancelled, "sidebar: place chats failed")
	if buf.Len() != 0 {
		t.Errorf("a demoted error printed below the configured level: %s", buf.String())
	}
}

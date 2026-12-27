package obs

import (
	"bytes"
	"context"
	"io"
	"log/slog"
	"sync"
	"testing"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	otellog "go.opentelemetry.io/otel/log"
	sdklog "go.opentelemetry.io/otel/sdk/log"
	"go.opentelemetry.io/otel/trace"
)

type recordingExporter struct {
	mu      sync.Mutex
	records []sdklog.Record
}

func (e *recordingExporter) Export(_ context.Context, rs []sdklog.Record) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	for _, r := range rs {
		e.records = append(e.records, r.Clone())
	}
	return nil
}
func (e *recordingExporter) Shutdown(context.Context) error   { return nil }
func (e *recordingExporter) ForceFlush(context.Context) error { return nil }

func TestLoggerExportsOverOTLP(t *testing.T) {
	traceID, _ := trace.TraceIDFromHex("0af7651916cd43dd8448eb211c80319c")
	spanID, _ := trace.SpanIDFromHex("b7ad6b7169203331")
	spanCtx := trace.ContextWithSpanContext(context.Background(), trace.NewSpanContext(trace.SpanContextConfig{
		TraceID: traceID, SpanID: spanID, TraceFlags: trace.FlagsSampled,
	}))

	for _, tc := range []struct {
		name     string
		log      func(*slog.Logger)
		exported bool
		severity otellog.Severity
		text     string
		traced   bool
	}{
		{"span from context", func(l *slog.Logger) { l.InfoContext(spanCtx, "m") }, true, otellog.SeverityInfo, "INFO", true},
		{"span from logr values", func(l *slog.Logger) {
			l.With(KeyTraceID, traceID.String(), KeySpanID, spanID.String()).Warn("m")
		}, true, otellog.SeverityWarn, "WARN", true},
		{"span from record attrs", func(l *slog.Logger) {
			l.Error("m", KeyTraceID, traceID.String(), KeySpanID, spanID.String())
		}, true, otellog.SeverityError, "ERROR", true},
		{"logr V(1) under debug level", func(l *slog.Logger) { l.Log(context.Background(), slog.Level(-1), "m") }, true, otellog.SeverityDebug, "DEBUG", false},
		{"below the configured level", func(l *slog.Logger) { l.Log(context.Background(), slog.Level(-5), "m") }, false, 0, "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv(LevelEnv, "debug")
			exp := &recordingExporter{}
			provider := sdklog.NewLoggerProvider(sdklog.WithProcessor(sdklog.NewSimpleProcessor(exp)))
			prev := otel.GetLoggerProvider()
			otel.SetLoggerProvider(provider)
			t.Cleanup(func() { otel.SetLoggerProvider(prev) })

			tc.log(loggerTo(io.Discard, "poseidon-test"))

			if !tc.exported {
				if len(exp.records) != 0 {
					t.Fatalf("exported %d records, want none", len(exp.records))
				}
				return
			}
			if len(exp.records) != 1 {
				t.Fatalf("exported %d records, want 1", len(exp.records))
			}
			r := exp.records[0]
			if r.Severity() != tc.severity || r.SeverityText() != tc.text {
				t.Errorf("severity = %v %q, want %v %q", r.Severity(), r.SeverityText(), tc.severity, tc.text)
			}
			if got := r.TraceID() == traceID && r.SpanID() == spanID; got != tc.traced {
				t.Errorf("trace = %s/%s, traced=%v want %v", r.TraceID(), r.SpanID(), got, tc.traced)
			}
			r.WalkAttributes(func(kv attribute.KeyValue) bool {
				switch string(kv.Key) {
				case KeyTraceID, KeySpanID, KeyService:
					t.Errorf("attribute %q exported; it belongs in the record or the resource", kv.Key)
				}
				return true
			})
		})
	}
}

func TestConsoleOutput(t *testing.T) {
	for _, tc := range []struct {
		name     string
		console  string
		endpoint string
		stdout   bool
	}{
		{"default writes stdout beside OTLP", "", "http://collector:4317", true},
		{"console off with export writes only OTLP", "false", "http://collector:4317", false},
		{"console off without export keeps stdout", "false", "", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv(LogConsoleEnv, tc.console)
			t.Setenv(OTLPEndpointEnv, tc.endpoint)
			var buf bytes.Buffer
			loggerTo(&buf, "poseidon-test").Info("m")
			if got := buf.Len() > 0; got != tc.stdout {
				t.Errorf("stdout written = %v, want %v: %q", got, tc.stdout, buf.String())
			}
		})
	}
}

func TestSetupLogsEndpoint(t *testing.T) {
	for _, tc := range []struct {
		name    string
		env     string
		opts    []LogsOption
		enabled bool
	}{
		{"no endpoint anywhere", "", nil, false},
		{"endpoint from the environment", "http://collector:4317", nil, true},
		{"endpoint from an option", "", []LogsOption{WithLogsEndpoint("collector:4317")}, true},
		{"empty option endpoint keeps export off", "http://collector:4317", []LogsOption{WithLogsEndpoint(" ")}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv(OTLPEndpointEnv, tc.env)
			prev := otel.GetLoggerProvider()
			t.Cleanup(func() { otel.SetLoggerProvider(prev) })
			h, err := SetupLogs(context.Background(), "poseidon-test", tc.opts...)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = h.Shutdown(context.Background()) })
			if h.Enabled != tc.enabled {
				t.Errorf("Enabled = %v, want %v", h.Enabled, tc.enabled)
			}
		})
	}
}

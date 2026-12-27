package obs

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"testing"

	"go.opentelemetry.io/otel/trace"
	"go.opentelemetry.io/otel/trace/noop"
)

// decode fails the test unless the buffer holds exactly one JSON object — the
// property a downstream stdout log parser depends on.
func decode(t *testing.T, buf *bytes.Buffer) map[string]any {
	t.Helper()
	var got map[string]any
	if err := json.Unmarshal(bytes.TrimSpace(buf.Bytes()), &got); err != nil {
		t.Fatalf("output is not a JSON object: %v\n%s", err, buf.String())
	}
	return got
}

func TestLoggerEmitsCanonicalKeys(t *testing.T) {
	var buf bytes.Buffer
	loggerTo(&buf, "poseidon-test").Info("hello", "vessel", "session-abc")

	got := decode(t, &buf)
	for k, want := range map[string]any{
		KeySeverity: "INFO",
		KeyMessage:  "hello",
		KeyService:  "poseidon-test",
		"vessel":    "session-abc",
	} {
		if got[k] != want {
			t.Errorf("%s = %v, want %v", k, got[k], want)
		}
	}
	// slog's own spellings must not survive, or the consumer reads severity off
	// a key that is no longer there.
	for _, k := range []string{slog.LevelKey, slog.MessageKey} {
		if _, ok := got[k]; ok {
			t.Errorf("slog key %q leaked into the payload: %s", k, buf.String())
		}
	}
}

func TestSeverityVocabulary(t *testing.T) {
	// WARNING is the one that cannot be derived from slog: it spells the level
	// WARN and neither consumer recognises that.
	for _, tc := range []struct {
		level slog.Level
		want  string
	}{
		{slog.LevelDebug, "DEBUG"},
		{slog.LevelInfo, "INFO"},
		{slog.LevelWarn, "WARNING"},
		{slog.LevelError, "ERROR"},
		// The logr bridge encodes controller-runtime's V(1) as slog level -1.
		{slog.LevelInfo - 1, "DEBUG"},
	} {
		if got := Severity(tc.level); got != tc.want {
			t.Errorf("Severity(%v) = %q, want %q", tc.level, got, tc.want)
		}
	}

	t.Setenv(LevelEnv, "debug")
	var buf bytes.Buffer
	loggerTo(&buf, "poseidon-test").Warn("careful")
	if got := decode(t, &buf); got[KeySeverity] != "WARNING" {
		t.Errorf("%s = %v, want WARNING", KeySeverity, got[KeySeverity])
	}
}

func TestLevelFromEnv(t *testing.T) {
	for in, want := range map[string]slog.Level{
		"":         slog.LevelInfo,
		"debug":    slog.LevelDebug,
		"INFO":     slog.LevelInfo,
		" warn ":   slog.LevelWarn,
		"warning":  slog.LevelWarn,
		"error":    slog.LevelError,
		"nonsense": slog.LevelInfo,
	} {
		t.Setenv(LevelEnv, in)
		if got := LevelFromEnv(); got != want {
			t.Errorf("LevelFromEnv(%q) = %v, want %v", in, got, want)
		}
	}
	// Unset is the production case, and shipping DEBUG there is what made 37k daily lines.
	t.Setenv(LevelEnv, "")
	var buf bytes.Buffer
	loggerTo(&buf, "poseidon-test").Debug("noisy")
	if buf.Len() != 0 {
		t.Errorf("debug line emitted at the default level: %s", buf.String())
	}
}

// sampledSpanContext is a valid span context with no SDK behind it — enough to
// exercise the extraction, which is all this phase installs.
func sampledSpanContext(t *testing.T) trace.SpanContext {
	t.Helper()
	traceID, err := trace.TraceIDFromHex("0102030405060708090a0b0c0d0e0f10")
	if err != nil {
		t.Fatalf("trace id: %v", err)
	}
	spanID, err := trace.SpanIDFromHex("1112131415161718")
	if err != nil {
		t.Fatalf("span id: %v", err)
	}
	return trace.NewSpanContext(trace.SpanContextConfig{
		TraceID:    traceID,
		SpanID:     spanID,
		TraceFlags: trace.FlagsSampled,
	})
}

// Ids are absent, not empty, without a recording span: an empty string would still fill
// the service column. A derived logger (Logger's own With, logr's WithValues) must keep stamping.
func TestTraceIDStamping(t *testing.T) {
	sc := sampledSpanContext(t)
	traced := trace.ContextWithSpanContext(context.Background(), sc)
	noopCtx, _ := noop.NewTracerProvider().Tracer("obs").Start(context.Background(), "span")
	cases := []struct {
		name    string
		ctx     context.Context
		derived bool
		want    bool
	}{
		{"recording span", traced, false, true},
		{"derived logger", traced, true, true},
		{"no span", context.Background(), false, false},
		{"non-recording span", noopCtx, false, false},
	}
	for _, tc := range cases {
		var buf bytes.Buffer
		logger := loggerTo(&buf, "poseidon-test")
		if tc.derived {
			logger = logger.With("controller", "vessel")
		}
		logger.InfoContext(tc.ctx, "msg")
		got := decode(t, &buf)
		for k, want := range map[string]string{KeyTraceID: sc.TraceID().String(), KeySpanID: sc.SpanID().String()} {
			v, ok := got[k]
			if ok != tc.want || (tc.want && v != want) {
				t.Errorf("%s: %s = %v (present %v), want present=%v", tc.name, k, v, ok, tc.want)
			}
		}
		if tc.derived && (got["controller"] != "vessel" || got[KeyService] != "poseidon-test") {
			t.Errorf("derived logger lost its bound attributes: %s", buf.String())
		}
	}
}

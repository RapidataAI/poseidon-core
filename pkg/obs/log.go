// Package obs holds the observability wiring shared by every Poseidon binary.
//
// Two pieces live here:
//
//   - The logger. All four binaries emit JSON on stdout under one set of key
//     names, so a log line's severity is something the sender states rather
//     than something a collector guesses from the output stream. Once
//     SetupLogs runs, every line is also pushed over OTLP (logs.go), or only
//     there when POSEIDON_LOG_CONSOLE=false.
//   - Metrics (metrics.go, instruments.go): the OTLP-push MeterProvider, the
//     explicit histogram bucket views, and the typed recording helpers whose
//     closed attribute enums keep series cardinality bounded.
//
// Two consumers depend on the log shape:
//
//   - GCP's log agent, which promotes `severity` and `message` out of a
//     structured payload into the entry itself.
//   - the deployment's log pipeline, which parses the same keys out of the
//     stdout of a binary that does not push its logs over OTLP.
//
// Both read the keys by name, and neither fails loudly when a name changes —
// the column simply goes empty. Treat the Key* constants as a cross-repo
// contract.
package obs

import (
	"context"
	"io"
	"log/slog"
	"os"
	"strings"

	"go.opentelemetry.io/otel/trace"
)

// Canonical log keys. See the package doc before renaming any of them.
const (
	KeySeverity = "severity"
	KeyMessage  = "message"
	KeyTraceID  = "trace_id"
	KeySpanID   = "span_id"
	KeyService  = "service"
)

// LevelEnv names the variable every binary honours to raise or lower its own
// verbosity without a code change. Unset means info.
const LevelEnv = "POSEIDON_LOG_LEVEL"

// Logger builds the logger a binary installs as its own, tagged with the
// service name that identifies it in the telemetry backend (`poseidon-operator`,
// `poseidon-gateway`, …).
//
// Output goes to stdout rather than stderr on purpose: a panic still lands on
// stderr and is still captured, while ordinary lines stop tripping the
// "stderr means error" heuristic that made every operator DEBUG line arrive as
// an ERROR row.
func Logger(service string) *slog.Logger {
	return loggerTo(os.Stdout, service)
}

func loggerTo(w io.Writer, service string) *slog.Logger {
	level := LevelFromEnv()
	h := slog.NewJSONHandler(w, &slog.HandlerOptions{
		Level:       level,
		ReplaceAttr: cloudLoggingKeys,
	})
	handlers := fanoutHandler{newOTLPHandler(level)}
	if consoleEnabled() {
		stdout := (&traceHandler{Handler: h}).WithAttrs([]slog.Attr{slog.String(KeyService, service)})
		handlers = append(handlers, stdout)
	}
	return slog.New(demoteClientGoneErrors(handlers))
}

// LevelFromEnv resolves POSEIDON_LOG_LEVEL. An unrecognised value yields info
// rather than an error: a typo in a Helm value must not silence a binary.
func LevelFromEnv() slog.Level {
	switch strings.ToLower(strings.TrimSpace(os.Getenv(LevelEnv))) {
	case "debug":
		return slog.LevelDebug
	case "warn", "warning":
		return slog.LevelWarn
	case "error":
		return slog.LevelError
	default:
		return slog.LevelInfo
	}
}

// cloudLoggingKeys renames slog's built-in keys to the canonical ones and emits
// the severity as a string.
func cloudLoggingKeys(groups []string, a slog.Attr) slog.Attr {
	// Only the record's own top-level keys are special; an attribute a caller
	// happened to name "msg" inside a group stays theirs.
	if len(groups) > 0 {
		return a
	}
	switch a.Key {
	case slog.LevelKey:
		if lvl, ok := a.Value.Any().(slog.Level); ok {
			return slog.String(KeySeverity, Severity(lvl))
		}
		a.Key = KeySeverity
	case slog.MessageKey:
		a.Key = KeyMessage
	}
	return a
}

// Severity maps a slog level onto the Cloud Logging / OTLP severity vocabulary.
//
// The mapping is by range, not by equality, because the logr bridge encodes
// controller-runtime's V-levels as negative slog levels (V(1) is level -1), and
// slog's own String() would render those as "DEBUG+3". Note WARNING: slog spells
// that level WARN and both consumers only recognise the longer name.
func Severity(l slog.Level) string {
	switch {
	case l >= slog.LevelError:
		return "ERROR"
	case l >= slog.LevelWarn:
		return "WARNING"
	case l >= slog.LevelInfo:
		return "INFO"
	default:
		return "DEBUG"
	}
}

// traceHandler stamps the active span's ids onto every record, which is what
// lets a trace and its logs join on an equality predicate instead of a text
// search. It reads the context only — installing the OTel SDK is a later phase,
// and until one runs there is no valid span context to find.
type traceHandler struct {
	slog.Handler
}

func (h *traceHandler) Handle(ctx context.Context, r slog.Record) error {
	if sc := trace.SpanContextFromContext(ctx); sc.IsValid() {
		r.AddAttrs(
			slog.String(KeyTraceID, sc.TraceID().String()),
			slog.String(KeySpanID, sc.SpanID().String()),
		)
	}
	return h.Handler.Handle(ctx, r)
}

func (h *traceHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	return &traceHandler{Handler: h.Handler.WithAttrs(attrs)}
}

// WithGroup nests the stamped ids inside the group along with every other
// record attribute — slog gives an inner handler no way to write outside an open
// group. That is why no Poseidon binary groups its logger: the canonical keys
// have to stay at the top level for the receiver to find them.
func (h *traceHandler) WithGroup(name string) slog.Handler {
	return &traceHandler{Handler: h.Handler.WithGroup(name)}
}

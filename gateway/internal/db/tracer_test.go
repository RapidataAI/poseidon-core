package db

import (
	"os"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"go.opentelemetry.io/otel"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
)

// A lock holder is known by its session number, so every span has to carry the one the server uses.
func TestSpansNameTheirSession(t *testing.T) {
	url := os.Getenv("POSEIDON_TEST_DATABASE_URL")
	if url == "" {
		t.Skip("POSEIDON_TEST_DATABASE_URL is not set")
	}
	recorder := tracetest.NewSpanRecorder()
	provider := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(recorder))
	before := otel.GetTracerProvider()
	otel.SetTracerProvider(provider)
	t.Cleanup(func() { otel.SetTracerProvider(before) })

	cfg, err := pgxpool.ParseConfig(url)
	if err != nil {
		t.Fatal(err)
	}
	cfg.MaxConns = 1
	cfg.ConnConfig.Tracer = NewTracer(nil)
	pool, err := pgxpool.NewWithConfig(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()

	ctx, root := provider.Tracer("test").Start(t.Context(), "request")
	var pid int64
	if err := pool.QueryRow(ctx, "SELECT pg_backend_pid()").Scan(&pid); err != nil {
		t.Fatal(err)
	}
	batch := &pgx.Batch{}
	batch.Queue("SELECT 1")
	if err := pool.SendBatch(ctx, batch).Close(); err != nil {
		t.Fatal(err)
	}
	root.End()

	named := map[string]bool{}
	for _, span := range recorder.Ended() {
		for _, a := range span.Attributes() {
			if a.Key == "postgresql.pid" {
				if a.Value.AsInt64() != pid {
					t.Errorf("%s names session %d, the server says %d", span.Name(), a.Value.AsInt64(), pid)
				}
				named[span.Name()] = true
			}
		}
	}
	if len(named) < 2 {
		t.Errorf("only %v name a session, want the query and the batch", named)
	}
}

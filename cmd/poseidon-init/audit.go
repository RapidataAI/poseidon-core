package main

import (
	"context"
	"io"
	"log/slog"
	"os"
	"time"

	"go.opentelemetry.io/otel/attribute"

	"github.com/RapidataAI/poseidon-core/pkg/obs"
)

const auditService = "poseidon-vessel"

// newAuditLogger exports the audit lines over OTLP when the vessel has an agent collector, else
// writes them as JSON to PID 1's stdout. Its resource carries no poseidon.harness: these are
// platform logs, not the agent's.
func newAuditLogger(ctx context.Context, vessel string) (*slog.Logger, func()) {
	handle, err := obs.SetupLogs(ctx, auditService,
		obs.WithLogsEndpoint(os.Getenv("POSEIDON_AGENT_OTLP_ENDPOINT")),
		obs.WithLogsAttributes(attribute.String("poseidon.vessel.name", vessel)))
	if err != nil || !handle.Enabled {
		if err != nil {
			slog.Warn("audit-proxy: OTLP log export off", "error", err)
		}
		return slog.New(slog.NewJSONHandler(auditSink(), &slog.HandlerOptions{ReplaceAttr: obsKeys})).
			With("service", auditService), func() {}
	}
	return slog.New(obs.OTLPHandler(slog.LevelInfo)), func() {
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = handle.Shutdown(shutdownCtx)
	}
}

// auditSink is PID 1's stdout, which the node's log agent reads as the container's log.
func auditSink() io.Writer {
	if f, err := os.OpenFile("/proc/1/fd/1", os.O_WRONLY|os.O_APPEND, 0); err == nil {
		return f
	}
	return os.Stderr
}

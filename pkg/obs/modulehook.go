package obs

import (
	"context"
	"regexp"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
)

// Outcomes of a call into a module's contribution.
const (
	HookOK      = "ok"
	HookError   = "error"
	HookTimeout = "timeout"
)

var (
	// hookOwner bounds the module attribute: "core" or a compiled-in module id.
	hookOwner  = regexp.MustCompile(`^[a-z][a-z0-9-]{0,62}$`)
	hookPoints = closedEnum("inbox", "mirror", "spawn", "start", "promote", "conversation", "overlay", "summary",
		"lister", "action", "turn_end", "channel", "restart", "vessel-create", "vessel-stop", "state", "lineage",
		"card_texts", "navigation", "chat_keeper", "chat_overlay", "credentials_overlay")
	hookResult = closedEnum(HookOK, HookError, HookTimeout)
)

// RecordModuleHook records one call core made into module's contribution at point
// ("inbox", "overlay", a feature origin, …), with its outcome (HookOK, HookError, HookTimeout).
func (m *GatewayMetrics) RecordModuleHook(ctx context.Context, module, point, outcome string, d time.Duration) {
	if m == nil {
		return
	}
	if !hookOwner.MatchString(module) {
		module = AttrOther
	}
	m.moduleHook.Record(ctx, d.Seconds(), metric.WithAttributes(
		attribute.String("module", module),
		attribute.String("point", hookPoints.clamp(point)),
		attribute.String("outcome", hookResult.clamp(outcome)),
	))
}

package ghinstall

import (
	"context"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"

	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
	"github.com/RapidataAI/poseidon-core/pkg/obs"
)

// metricToken is a cross-repo name: dashboards count installation tokens by it.
const metricToken = "poseidon.github.token"

// Events on an installation token the gateway holds for a workload.
const (
	tokenMint   = "mint"
	tokenRenew  = "renew"
	tokenRevoke = "revoke"
	tokenError  = "error"
)

type tokenMetrics struct{ counter metric.Int64Counter }

func newTokenMetrics(m moduleapi.Metrics) tokenMetrics {
	if m == nil {
		return tokenMetrics{}
	}
	c, err := m.Meter().Int64Counter(metricToken,
		metric.WithDescription("GitHub App installation tokens minted, renewed and revoked for workloads"))
	if err != nil {
		return tokenMetrics{}
	}
	return tokenMetrics{counter: c}
}

// record counts one token event; readOnly marks a contents:read mint.
func (t tokenMetrics) record(ctx context.Context, event string, readOnly bool) {
	if t.counter == nil {
		return
	}
	switch event {
	case tokenMint, tokenRenew, tokenRevoke, tokenError:
	default:
		event = obs.AttrOther
	}
	t.counter.Add(ctx, 1, metric.WithAttributes(attribute.String("event", event), attribute.Bool("read_only", readOnly)))
}

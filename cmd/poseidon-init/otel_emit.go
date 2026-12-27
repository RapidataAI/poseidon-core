package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"io"
	"net/url"
	"os"
	"strings"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/exporters/otlp/otlplog/otlploggrpc"
	"go.opentelemetry.io/otel/log"
	sdklog "go.opentelemetry.io/otel/sdk/log"
	"go.opentelemetry.io/otel/sdk/resource"

	"github.com/RapidataAI/poseidon-core/pkg/envutil"
)

const (
	otelEmitTimeout      = 5 * time.Second
	otelEmitMaxTextBytes = 64 * 1024
	otelEmitMaxToolBytes = 32 * 1024
)

type otelEmitEvent struct {
	Event       string          `json:"event"`
	Timestamp   any             `json:"timestamp,omitempty"`
	SessionID   string          `json:"session_id,omitempty"`
	Model       string          `json:"model,omitempty"`
	Prompt      string          `json:"prompt,omitempty"`
	Response    string          `json:"response,omitempty"`
	Error       string          `json:"error,omitempty"`
	ToolName    string          `json:"tool_name,omitempty"`
	ToolInput   json.RawMessage `json:"tool_input,omitempty"`
	ToolOutput  json.RawMessage `json:"tool_output,omitempty"`
	ToolSuccess *bool           `json:"tool_success,omitempty"`
	DurationMs  *int64          `json:"duration_ms,omitempty"`
	Tokens      *otelEmitTokens `json:"tokens,omitempty"`
	CostUSD     float64         `json:"cost_usd,omitempty"`
}

type otelEmitTokens struct {
	Input         int64 `json:"input"`
	Output        int64 `json:"output"`
	CacheRead     int64 `json:"cache_read"`
	CacheCreation int64 `json:"cache_creation"`
}

// runEmitOTel reads NDJSON agent events from stdin and exports them via OTLP/gRPC
// to POSEIDON_AGENT_OTLP_ENDPOINT. Best-effort: always returns 0 so hooks never fail.
func runEmitOTel(args []string) int {
	fs := flag.NewFlagSet("emit-otel", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	service := fs.String("service", "", "OTel service.name")
	if err := fs.Parse(args); err != nil {
		return 0
	}

	endpoint := strings.TrimSpace(os.Getenv("POSEIDON_AGENT_OTLP_ENDPOINT"))
	if endpoint == "" {
		return 0
	}
	svc := strings.TrimSpace(*service)
	if svc == "" {
		svc = strings.TrimSpace(os.Getenv("POSEIDON_HARNESS"))
	}
	if svc == "" {
		return 0
	}

	events := decodeOTelEvents(os.Stdin)
	if len(events) == 0 {
		return 0
	}

	ctx, cancel := context.WithTimeout(context.Background(), otelEmitTimeout)
	defer cancel()

	exporter, err := newOTLPLogExporter(ctx, endpoint)
	if err != nil {
		return 0
	}

	res := buildAgentResource(svc, os.Getenv("POSEIDON_AGENT_OTEL_RESOURCE_ATTRIBUTES"))
	captureContent := envutil.Bool("POSEIDON_AGENT_OTEL_CAPTURE_CONTENT")
	_ = exportOTelEvents(ctx, exporter, res, events, time.Now, captureContent)
	return 0
}

func newOTLPLogExporter(ctx context.Context, endpoint string) (sdklog.Exporter, error) {
	opts := []otlploggrpc.Option{
		otlploggrpc.WithTimeout(otelEmitTimeout),
		otlploggrpc.WithRetry(otlploggrpc.RetryConfig{Enabled: false}),
	}
	if strings.HasPrefix(endpoint, "http://") || strings.HasPrefix(endpoint, "https://") {
		opts = append(opts, otlploggrpc.WithEndpointURL(endpoint))
	} else {
		opts = append(opts, otlploggrpc.WithEndpoint(endpoint), otlploggrpc.WithInsecure())
	}
	return otlploggrpc.New(ctx, opts...)
}

func exportOTelEvents(
	ctx context.Context,
	exporter sdklog.Exporter,
	res *resource.Resource,
	events []otelEmitEvent,
	now func() time.Time,
	captureContent bool,
) error {
	provider := sdklog.NewLoggerProvider(
		sdklog.WithResource(res),
		sdklog.WithProcessor(sdklog.NewBatchProcessor(exporter,
			sdklog.WithExportTimeout(otelEmitTimeout),
			sdklog.WithMaxQueueSize(len(events)+16),
			sdklog.WithExportMaxBatchSize(len(events)+16),
		)),
	)
	logger := provider.Logger("poseidon-init")
	for _, ev := range events {
		rec := buildLogRecord(ev, now(), captureContent)
		logger.Emit(ctx, rec)
	}
	return provider.Shutdown(ctx)
}

func decodeOTelEvents(r io.Reader) []otelEmitEvent {
	br := bufio.NewReader(r)
	var events []otelEmitEvent
	for {
		line, err := br.ReadBytes('\n')
		trimmed := bytes.TrimSpace(line)
		if len(trimmed) > 0 {
			var ev otelEmitEvent
			if json.Unmarshal(trimmed, &ev) == nil && strings.TrimSpace(ev.Event) != "" {
				events = append(events, ev)
			}
		}
		if err != nil {
			break
		}
	}
	return events
}

// buildAgentResource constructs the OTel Resource from POSEIDON_AGENT_OTEL_RESOURCE_ATTRIBUTES
// without reading standard OTEL_* environment variables.
func buildAgentResource(service, rawAttrs string) *resource.Resource {
	var attrs []attribute.KeyValue
	for pair := range strings.SplitSeq(rawAttrs, ",") {
		pair = strings.TrimSpace(pair)
		if pair == "" {
			continue
		}
		k, v, ok := strings.Cut(pair, "=")
		if !ok {
			continue
		}
		k = strings.TrimSpace(k)
		if k == "" || k == "service.name" {
			continue
		}
		if decoded, err := url.PathUnescape(v); err == nil {
			v = decoded
		}
		attrs = append(attrs, attribute.String(k, v))
	}
	attrs = append(attrs, attribute.String("service.name", service))
	return resource.NewWithAttributes("", attrs...)
}

func buildLogRecord(ev otelEmitEvent, fallbackNow time.Time, captureContent bool) log.Record {
	var rec log.Record
	ts := parseEventTimestamp(ev.Timestamp, fallbackNow)
	rec.SetTimestamp(ts)
	rec.SetObservedTimestamp(fallbackNow)
	rec.SetEventName(ev.Event)
	rec.SetBody(attribute.StringValue(ev.Event))
	if ev.Event == "error" {
		rec.SetSeverity(log.SeverityError)
		rec.SetSeverityText("ERROR")
	} else {
		rec.SetSeverity(log.SeverityInfo)
		rec.SetSeverityText("INFO")
	}

	kvs := []attribute.KeyValue{
		attribute.String("agent.event", ev.Event),
		attribute.String("event.name", ev.Event),
	}
	if ev.SessionID != "" {
		kvs = append(kvs, attribute.String("agent.session_id", ev.SessionID))
	}
	if ev.Model != "" {
		kvs = append(kvs, attribute.String("agent.model", ev.Model))
	}

	switch ev.Event {
	case "api_request":
		var in, out, cacheRead, cacheCreate int64
		if ev.Tokens != nil {
			in = ev.Tokens.Input
			out = ev.Tokens.Output
			cacheRead = ev.Tokens.CacheRead
			cacheCreate = ev.Tokens.CacheCreation
		}
		total := in + out + cacheRead + cacheCreate
		kvs = append(kvs,
			attribute.Int64("agent.tokens.input", in),
			attribute.Int64("agent.tokens.output", out),
			attribute.Int64("agent.tokens.cache_read", cacheRead),
			attribute.Int64("agent.tokens.cache_creation", cacheCreate),
			attribute.Int64("agent.tokens.total", total),
			attribute.Float64("agent.cost_usd", ev.CostUSD),
		)
	case "user_prompt":
		if captureContent {
			kvs = append(kvs, attribute.String("agent.prompt", truncateUTF8(ev.Prompt, otelEmitMaxTextBytes)))
		}
	case "assistant_response":
		if captureContent {
			kvs = append(kvs, attribute.String("agent.response", truncateUTF8(ev.Response, otelEmitMaxTextBytes)))
		}
	case "tool_result":
		success := ev.Error == ""
		if ev.ToolSuccess != nil {
			success = *ev.ToolSuccess
		}
		kvs = append(kvs,
			attribute.String("agent.tool.name", ev.ToolName),
			attribute.Bool("agent.tool.success", success),
		)
		if captureContent {
			kvs = append(kvs,
				attribute.String("agent.tool.input", truncateUTF8(rawJSONToString(ev.ToolInput), otelEmitMaxToolBytes)),
				attribute.String("agent.tool.output", truncateUTF8(rawJSONToString(ev.ToolOutput), otelEmitMaxToolBytes)),
			)
		}
		if ev.DurationMs != nil {
			kvs = append(kvs, attribute.Int64("agent.duration_ms", *ev.DurationMs))
		}
		if captureContent && ev.Error != "" {
			kvs = append(kvs, attribute.String("agent.error", truncateUTF8(ev.Error, otelEmitMaxToolBytes)))
		}
	case "error":
		if captureContent && ev.Error != "" {
			kvs = append(kvs, attribute.String("agent.error", truncateUTF8(ev.Error, otelEmitMaxTextBytes)))
		}
	}

	rec.AddAttributes(kvs...)
	return rec
}

func parseEventTimestamp(raw any, fallback time.Time) time.Time {
	switch v := raw.(type) {
	case string:
		s := strings.TrimSpace(v)
		if s == "" {
			return fallback
		}
		if t, err := time.Parse(time.RFC3339Nano, s); err == nil {
			return t
		}
	case float64:
		if v <= 0 {
			return fallback
		}
		switch {
		case v >= 1e14:
			return time.UnixMicro(int64(v))
		case v >= 1e11:
			return time.UnixMilli(int64(v))
		default:
			sec := int64(v)
			nsec := int64((v - float64(sec)) * 1e9)
			return time.Unix(sec, nsec)
		}
	}
	return fallback
}

func rawJSONToString(raw json.RawMessage) string {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" || trimmed == "null" {
		return ""
	}
	var s string
	if err := json.Unmarshal(raw, &s); err == nil {
		return s
	}
	return trimmed
}

func truncateUTF8(s string, maxBytes int) string {
	if len(s) <= maxBytes {
		return s
	}
	i := maxBytes
	if (s[i] & 0xC0) == 0x80 {
		for i > 0 && (s[i-1]&0xC0) == 0x80 {
			i--
		}
		if i > 0 {
			i--
		}
	}
	return s[:i]
}

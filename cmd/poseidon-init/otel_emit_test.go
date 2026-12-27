package main

import (
	"context"
	"strings"
	"testing"
	"time"

	"go.opentelemetry.io/otel/attribute"
	sdklog "go.opentelemetry.io/otel/sdk/log"
)

type captureLogExporter struct {
	records []sdklog.Record
}

func (c *captureLogExporter) Export(_ context.Context, records []sdklog.Record) error {
	for _, r := range records {
		c.records = append(c.records, r.Clone())
	}
	return nil
}

func (c *captureLogExporter) Shutdown(context.Context) error   { return nil }
func (c *captureLogExporter) ForceFlush(context.Context) error { return nil }

func recordAttrs(r sdklog.Record) map[string]any {
	out := map[string]any{}
	r.WalkAttributes(func(kv attribute.KeyValue) bool {
		switch kv.Value.Type() {
		case attribute.STRING:
			out[string(kv.Key)] = kv.Value.AsString()
		case attribute.INT64:
			out[string(kv.Key)] = kv.Value.AsInt64()
		case attribute.FLOAT64:
			out[string(kv.Key)] = kv.Value.AsFloat64()
		case attribute.BOOL:
			out[string(kv.Key)] = kv.Value.AsBool()
		}
		return true
	})
	return out
}

func TestExportOTelEvents(t *testing.T) {
	ndjson := strings.Join([]string{
		`{"event":"user_prompt","timestamp":"2026-12-01T12:00:00Z","session_id":"s1","model":"model-1","prompt":"hello"}`,
		`{"event":"bad","model":{"object":"ignored"}}`,
		`{"event":"api_request","timestamp":1796128748924803,"session_id":"s1","model":"model-1","tokens":{"input":100,"output":40,"cache_read":250,"cache_creation":10},"cost_usd":0}`,
		`{"event":"tool_result","timestamp":1796128749000,"session_id":"s1","model":"model-1","tool_name":"Read","tool_input":{"path":"a.go"},"tool_output":"package a","tool_success":true,"duration_ms":42}`,
		`{"event":"assistant_response","session_id":"s1","model":"model-1","response":"done"}`,
		`{"event":"error","session_id":"s1","model":"model-1","error":"boom"}`,
	}, "\n")

	events := decodeOTelEvents(strings.NewReader(ndjson))
	if len(events) != 5 {
		t.Fatalf("decoded %d events, want 5", len(events))
	}

	res := buildAgentResource("stub",
		"poseidon.harness=stub,poseidon.vessel=ves-1,poseidon.owner=ada+dev@example.com,poseidon.parent=,service.name=ignored")
	exp := &captureLogExporter{}
	fixedNow := time.Date(2026, 12, 1, 13, 0, 0, 0, time.UTC)
	if err := exportOTelEvents(context.Background(), exp, res, events, func() time.Time { return fixedNow }, true); err != nil {
		t.Fatalf("exportOTelEvents(capture=true): %v", err)
	}
	if len(exp.records) != 5 {
		t.Fatalf("exported %d records, want 5", len(exp.records))
	}

	resMap := map[string]string{}
	for _, kv := range exp.records[0].Resource().Attributes() {
		resMap[string(kv.Key)] = kv.Value.AsString()
	}
	for k, want := range map[string]string{
		"service.name":     "stub",
		"poseidon.harness": "stub",
		"poseidon.vessel":  "ves-1",
		"poseidon.owner":   "ada+dev@example.com",
		"poseidon.parent":  "",
	} {
		if got := resMap[k]; got != want {
			t.Errorf("resource[%q] = %q, want %q", k, got, want)
		}
	}

	checks := []struct {
		idx   int
		want  map[string]any
		wantT time.Time
	}{
		{
			idx: 0,
			want: map[string]any{
				"agent.event":      "user_prompt",
				"event.name":       "user_prompt",
				"agent.session_id": "s1",
				"agent.model":      "model-1",
				"agent.prompt":     "hello",
			},
			wantT: time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC),
		},
		{
			idx: 1,
			want: map[string]any{
				"agent.event":                 "api_request",
				"event.name":                  "api_request",
				"agent.tokens.input":          int64(100),
				"agent.tokens.output":         int64(40),
				"agent.tokens.cache_read":     int64(250),
				"agent.tokens.cache_creation": int64(10),
				"agent.tokens.total":          int64(400),
				"agent.cost_usd":              float64(0),
			},
			wantT: time.UnixMicro(1796128748924803),
		},
		{
			idx: 2,
			want: map[string]any{
				"agent.event":        "tool_result",
				"event.name":         "tool_result",
				"agent.tool.name":    "Read",
				"agent.tool.input":   `{"path":"a.go"}`,
				"agent.tool.output":  "package a",
				"agent.tool.success": true,
				"agent.duration_ms":  int64(42),
			},
			wantT: time.UnixMilli(1796128749000),
		},
		{
			idx: 3,
			want: map[string]any{
				"agent.event":    "assistant_response",
				"event.name":     "assistant_response",
				"agent.response": "done",
			},
			wantT: fixedNow,
		},
		{
			idx: 4,
			want: map[string]any{
				"agent.event": "error",
				"event.name":  "error",
				"agent.error": "boom",
			},
			wantT: fixedNow,
		},
	}

	for _, tc := range checks {
		r := exp.records[tc.idx]
		if !r.Timestamp().Equal(tc.wantT) {
			t.Errorf("record[%d] timestamp = %v, want %v", tc.idx, r.Timestamp(), tc.wantT)
		}
		got := recordAttrs(r)
		for k, w := range tc.want {
			if got[k] != w {
				t.Errorf("record[%d] attr[%q] = %#v, want %#v", tc.idx, k, got[k], w)
			}
		}
	}

	// Default-off content capture drops prompt, response, tool input/output, and free-form error text.
	noContent := &captureLogExporter{}
	errTool := append(events, otelEmitEvent{Event: "tool_result", ToolName: "Bash", Error: "secret-stderr"})
	if err := exportOTelEvents(context.Background(), noContent, res, errTool, func() time.Time { return fixedNow }, false); err != nil {
		t.Fatalf("exportOTelEvents(capture=false): %v", err)
	}
	for i, r := range noContent.records {
		got := recordAttrs(r)
		for _, forbidden := range []string{"agent.prompt", "agent.response", "agent.tool.input", "agent.tool.output", "agent.error"} {
			if _, ok := got[forbidden]; ok {
				t.Errorf("capture=false record[%d] leaked %s=%#v", i, forbidden, got[forbidden])
			}
		}
	}
	if got := recordAttrs(noContent.records[2]); got["agent.tool.name"] != "Read" || got["agent.tool.success"] != true {
		t.Errorf("capture=false dropped tool metadata: %#v", got)
	}
}

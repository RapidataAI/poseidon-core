package agentapi

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/RapidataAI/poseidon-core/gateway/internal/agents"
	"github.com/RapidataAI/poseidon-core/gateway/internal/agents/agentstest"
	"github.com/RapidataAI/poseidon-core/gateway/internal/chathub"
	"github.com/RapidataAI/poseidon-core/gateway/internal/chatstore"
	"github.com/RapidataAI/poseidon-core/gateway/internal/tooluse"
)

type fakeToolLog struct {
	chats    map[string]string // external key → chat id
	recorded []chatstore.ToolEvent
	details  []*tooluse.Detail
}

func (f *fakeToolLog) ChatIDBySourceKey(_ context.Context, _, key string) (string, error) {
	return f.chats[key], nil
}

func (f *fakeToolLog) RecordToolEvent(_ context.Context, chatID, tool string, s tooluse.Step) (chatstore.ToolEvent, error) {
	ev := chatstore.ToolEvent{ID: int64(len(f.recorded) + 1), Tool: tool + "@" + chatID, Verb: s.Verb, Target: s.Target, Summary: s.Summary, Result: s.Result, Plan: s.Plan, DurationMs: s.DurationMs}
	f.recorded = append(f.recorded, ev)
	f.details = append(f.details, s.Detail)
	return ev, nil
}

// postTool logs one call from vesselName's chat in pane sessionKey, as a tool.finished event does.
func postTool(t *testing.T, h *ToolLog, vesselName, sessionKey string, call tooluse.Call) {
	t.Helper()
	if err := h.record(context.Background(), dashboardVessel(vesselName), sessionKey, call); err != nil {
		t.Fatal(err)
	}
}

func TestToolLogLogsASummarizedScrubbedCallAndNudgesTheChat(t *testing.T) {
	log := &fakeToolLog{chats: map[string]string{"session-a": "chat-1"}}
	hub := chathub.New()
	events, cancel := hub.Subscribe("session-a")
	defer cancel()
	h := &ToolLog{ChatStore: log, Hub: hub}

	token := "ghp_" + "abcdefghijklmnopqrstuvwxyz0123456789AB"
	postTool(t, h, "session-a", "", tooluse.Call{Tool: "Bash", DurationMs: 1834,
		Input: map[string]any{"command": "curl -H 'Authorization: Bearer " + token + "' x",
			"description": "Fetch x with " + token},
		Response: map[string]any{"stdout": "GITHUB_TOKEN=" + token}})
	if len(log.recorded) != 1 {
		t.Fatalf("recorded %+v", log.recorded)
	}
	got := log.recorded[0]
	if got.Tool != "Bash@chat-1" || got.Verb != "Run" || got.DurationMs != 1834 || strings.Contains(got.Target+got.Summary, "ghp_abcdefghijklmnop") ||
		!strings.HasPrefix(got.Summary, "Fetch x with ") {
		t.Fatalf("recorded %+v; want a 1834ms Run in chat-1, described, with the token scrubbed", got)
	}
	if d := log.details[0]; d == nil || !strings.HasPrefix(d.Input, "curl -H") ||
		strings.Contains(d.Input+d.Output, "ghp_abcdefghijklmnop") {
		t.Fatalf("detail %+v; want the whole command and its output, token scrubbed", d)
	}
	select {
	case ev := <-events:
		if ev.Kind != chathub.KindTool {
			t.Fatalf("published %+v, want a tool event", ev)
		}
	case <-time.After(time.Second):
		t.Fatal("the chat's open dashboards were not told")
	}
}

func TestToolLogDropsWhatItDoesNotLog(t *testing.T) {
	agentstest.Declare(t, agents.New(), nil)
	log := &fakeToolLog{chats: map[string]string{"session-a": "chat-1"}}
	h := &ToolLog{ChatStore: log, Hub: chathub.New()}
	for _, tc := range []struct{ vessel, key, tool string }{
		{"session-a", "", "question"},         // a question to the human
		{"session-b", "", "Read"},             // a vessel with no chat
		{"session-a", "chat-unknown", "Read"}, // a chat sharing the pod
	} {
		postTool(t, h, tc.vessel, tc.key, tooluse.Call{Tool: tc.tool, Harness: agentstest.Harness, Input: map[string]any{"file_path": "a.go"}})
	}
	if len(log.recorded) != 0 {
		t.Fatalf("recorded %+v", log.recorded)
	}
}

package agentapi

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"
	"github.com/RapidataAI/poseidon-core/gateway/internal/agents"
	"github.com/RapidataAI/poseidon-core/gateway/internal/agents/agentstest"
	"github.com/RapidataAI/poseidon-core/gateway/internal/chathub"
	"github.com/RapidataAI/poseidon-core/gateway/internal/extpoints"
	"github.com/RapidataAI/poseidon-core/pkg/chatsession"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
)

// POST /agent/events records each canonical event in the chat's turn state, its live status line, its transcript,
// its tool log and its waiting notice, drops an event it does not know and refuses one without a name.
func TestEvents(t *testing.T) {
	agents.Describe(agentstest.Module, moduleapi.AgentIDs{Harnesses: []string{agentstest.Harness}},
		[]moduleapi.Harness{agentstest.Descriptor})
	type seen struct {
		chat     poseidonv1alpha1.VesselChat
		frames   []string
		appended []string
		tools    int
	}
	for _, tc := range []struct {
		name, body string
		code       int
		ok         func(seen) bool
	}{
		{"a turn starts busy and thinking, with the person's message", `{"event":"turn.started","data":{"prompt":"hi"}}`, 204,
			func(s seen) bool {
				return s.chat.Activity == poseidonv1alpha1.VesselActivityBusy && strings.Join(s.frames, "|") == "status:thinking:Thinking…" &&
					strings.Join(s.appended, "|") == "user:hi"
			}},
		{"a bare slash command is no message", `{"event":"turn.started","data":{"prompt":"/compact"}}`, 204,
			func(s seen) bool {
				return s.chat.Activity == poseidonv1alpha1.VesselActivityBusy && len(s.appended) == 0
			}},
		{"an injected turn is no message", `{"event":"turn.started","data":{"prompt":"<system-reminder>x"}}`, 204,
			func(s seen) bool { return len(s.appended) == 0 }},
		{"a slash command with arguments is the person's", `{"event":"turn.started","data":{"prompt":"/review the diff"}}`, 204,
			func(s seen) bool { return strings.Join(s.appended, "|") == "user:/review the diff" }},
		{"a shell call reads by what it runs", `{"event":"tool.started","data":{"name":"bash","input":{"command":"git clone https://github.com/a/repo.git"}}}`, 204,
			func(s seen) bool { return strings.Join(s.frames, "|") == "status:tool:Cloning repo" }},
		{"a tool by what the descriptor says it does", `{"event":"tool.started","data":{"name":"Read"}}`, 204,
			func(s seen) bool { return strings.Join(s.frames, "|") == "status:tool:Reading files" }},
		{"an unknown tool by its name", `{"event":"tool.started","data":{"name":"mcp__example__get"}}`, 204,
			func(s seen) bool { return strings.Join(s.frames, "|") == "status:tool:Running mcp__example__get" }},
		{"a question tool waits", `{"event":"tool.started","data":{"name":"question"}}`, 204,
			func(s seen) bool { return strings.Join(s.frames, "|") == "status:waiting:Waiting for you" }},
		{"a finished call goes to the tool log", `{"event":"tool.finished","data":{"name":"bash","input":{"command":"ls"},"output":{"stdout":"a"},"durationMs":4}}`, 204,
			func(s seen) bool { return s.tools == 1 }},
		{"a plan waits, with its notice", `{"event":"turn.waiting","data":{"kind":"plan"}}`, 204,
			func(s seen) bool {
				return s.chat.Activity == poseidonv1alpha1.VesselActivityWaiting && s.chat.WaitingKind == poseidonv1alpha1.WaitKindPlan &&
					strings.HasPrefix(s.chat.WaitingReason, "I've finished planning")
			}},
		{"an answer resumes", `{"event":"turn.resumed","data":{}}`, 204,
			func(s seen) bool { return s.chat.Activity == poseidonv1alpha1.VesselActivityBusy }},
		{"a turn ends with its reply", `{"event":"turn.ended","data":{"text":"done","anchor":"u1","reason":"completed"}}`, 204,
			func(s seen) bool {
				return s.chat.Activity == poseidonv1alpha1.VesselActivityIdle && s.chat.LastTurnReason == poseidonv1alpha1.VesselTurnCompleted &&
					strings.Join(s.appended, "|") == "assistant:done@u1" && strings.Join(s.frames, "|") == "text:done|status:idle:"
			}},
		{"a refused reply still ends the turn, and asks the pod to resend", `{"event":"turn.ended","data":{"text":"done","reason":"completed"}}`, 503,
			func(s seen) bool {
				return s.chat.Activity == poseidonv1alpha1.VesselActivityIdle && len(s.appended) == 0
			}},
		{"a failed turn names its error", `{"event":"turn.failed","data":{"error":"rate_limit"}}`, 204,
			func(s seen) bool {
				return s.chat.LastTurnReason == poseidonv1alpha1.VesselTurnError && s.chat.LastTurnDetail == "rate_limit"
			}},
		{"subagents count", `{"event":"subagent.started","data":{}}`, 204, func(s seen) bool { return s.chat.Subagents == 1 }},
		{"an unknown event is accepted and dropped", `{"event":"turn.paused","data":{"text":7}}`, 202,
			func(s seen) bool { return len(s.frames) == 0 && len(s.appended) == 0 }},
		{"a known event with malformed data", `{"event":"turn.ended","data":{"text":7}}`, 400, func(seen) bool { return true }},
		{"no event", `{"data":{}}`, 400, func(seen) bool { return true }},
		{"not an event", `{"event":`, 400, func(seen) bool { return true }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			self := vesDashboardDedicated("dash-ev", "dash-ev-auth", "riley@example.com")
			channels := extpoints.NewChannels()
			// The 503 row runs on a channel-origin vessel whose channel refuses replies.
			if tc.code == http.StatusServiceUnavailable {
				self = ves("dash-ev", "dash-ev-auth")
				if err := channels.Claim("example-chat", chatsession.UnlabeledSource, testChannel{delivers: true, refuses: true}); err != nil {
					t.Fatal(err)
				}
			}
			self.Spec.Harness = agentstest.Harness
			th := newHarness(t, self, sec("dash-ev-auth", "good-token"))
			hub := chathub.New()
			frames, cancel := hub.Subscribe("dash-ev")
			defer cancel()
			rec, tools := &fakeRecorder{}, &fakeToolLog{chats: map[string]string{"dash-ev": "chat-1"}}
			h := &EventsHandler{Activity: &ActivityStore{Router: th.router, Chats: &fakeTurnRecorder{}},
				Status: &StatusLine{Hub: hub}, Stream: &ChatStreamHandler{ChatStore: rec, Hub: hub, Channels: channels},
				Tool: &ToolLog{ChatStore: tools, Hub: chathub.New()}, Notify: &WaitNotice{Router: th.router}}
			r := httptest.NewRequest(http.MethodPost, "/agent/events", strings.NewReader(tc.body))
			r.Header.Set("Authorization", "Bearer good-token")
			r.Header.Set(VesselHeader, "dash-ev")
			w := httptest.NewRecorder()
			th.auth.HotMiddleware(http.HandlerFunc(h.HandleEvent)).ServeHTTP(w, r)
			if w.Code != tc.code {
				t.Fatalf("status %d, want %d: %s", w.Code, tc.code, w.Body)
			}
			s := seen{chat: chatOf(readActivity(t, th.client, "dash-ev"), ownChat), tools: len(tools.recorded)}
			for len(frames) > 0 {
				ev := <-frames
				if ev.Kind == chathub.KindStatus {
					s.frames = append(s.frames, "status:"+ev.Phase+":"+ev.Label)
				} else {
					s.frames = append(s.frames, "text:"+ev.Text)
				}
			}
			for _, a := range rec.appended {
				m := a.role + ":" + a.text
				if a.transcriptUUID != "" {
					m += "@" + a.transcriptUUID
				}
				s.appended = append(s.appended, m)
			}
			if !tc.ok(s) {
				t.Errorf("saw %+v", s)
			}
		})
	}
}

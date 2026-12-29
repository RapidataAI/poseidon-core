package agentapi

import (
	"cmp"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"
	"github.com/RapidataAI/poseidon-core/gateway/internal/agents"
	"github.com/RapidataAI/poseidon-core/gateway/internal/agents/agentstest"
	"github.com/RapidataAI/poseidon-core/gateway/internal/chatstore"
	"github.com/RapidataAI/poseidon-core/gateway/internal/extpoints"
	"github.com/RapidataAI/poseidon-core/gateway/internal/vessel"
	"github.com/RapidataAI/poseidon-core/pkg/chatsession"
	"github.com/RapidataAI/poseidon-core/pkg/harness"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
	"github.com/RapidataAI/poseidon-core/pkg/obs"
)

// fakeTurnRecorder captures the (source, external_key) pairs the turn-end stamp
// addresses, so a test can assert both that it fired and where it landed.
type fakeTurnRecorder struct {
	turns []string
	taint string
}

func (f *fakeTurnRecorder) MarkAgentTurn(_ context.Context, source, externalKey string) error {
	f.turns = append(f.turns, source+"/"+externalKey)
	return nil
}

func (f *fakeTurnRecorder) ChatBySourceKey(_ context.Context, _, externalKey string) (chatstore.ChatRecord, bool, error) {
	return chatstore.ChatRecord{ID: "cht_" + externalKey, Title: "Fix the cap", AuthorEmail: "alex@example.com", Taint: f.taint}, true, nil
}

// fakeTurnEnds is one module listening for turn ends; each lands on its channel.
type fakeTurnEnds chan moduleapi.TurnEnd

func (f fakeTurnEnds) TurnEnds() []extpoints.NamedTurnEnd {
	return []extpoints.NamedTurnEnd{{Module: "notifications", Hook: func(_ context.Context, ev moduleapi.TurnEnd) { f <- ev }}}
}

func (fakeTurnEnds) Metrics() *obs.GatewayMetrics { return nil }

func serveActivity(t *testing.T, h *testHarness, vesselName, body string) *httptest.ResponseRecorder {
	t.Helper()
	return serveActivityWith(t, h, nil, vesselName, body)
}

func serveActivityWith(t *testing.T, h *testHarness, chats chatTurnRecorder, vesselName, body string) *httptest.ResponseRecorder {
	t.Helper()
	return serveActivityTo(t, h, &ActivityStore{Router: h.router, Chats: chats}, vesselName, body)
}

// serveActivityTo records one turn-state report from vesselName as an event does, answering 204 when it landed.
func serveActivityTo(t *testing.T, h *testHarness, handler *ActivityStore, vesselName, body string) *httptest.ResponseRecorder {
	t.Helper()
	var req ActivityRequest
	if err := json.Unmarshal([]byte(body), &req); err != nil {
		t.Fatal(err)
	}
	w := httptest.NewRecorder()
	if err := handler.record(context.Background(), ptr(readActivity(t, h.client, vesselName)), req); err != nil {
		w.Code = http.StatusInternalServerError
		return w
	}
	w.Code = http.StatusNoContent
	return w
}

func readActivity(t *testing.T, c client.Client, name string) poseidonv1alpha1.Vessel {
	t.Helper()
	var v poseidonv1alpha1.Vessel
	if err := c.Get(context.Background(), client.ObjectKey{Namespace: "poseidon", Name: name}, &v); err != nil {
		t.Fatalf("get %s: %v", name, err)
	}
	return v
}

// chatOf is chat id's state on v.
func chatOf(v poseidonv1alpha1.Vessel, id string) poseidonv1alpha1.VesselChat {
	c, _ := v.Chat(id)
	return c
}

// A report lands on the chat its pane runs (another chat's state and turn record stay as they were);
// busy and waiting keep the vessel warm, only idle records the turn's verdict, and a pane no chat runs
// in changes nothing.
func TestActivity_RecordsTheReportingSession(t *testing.T) {
	type ves = poseidonv1alpha1.Vessel
	own := func(v ves) poseidonv1alpha1.VesselChat { return chatOf(v, ownChat) }
	errorTurn := `{"state":"idle","reason":"error","detail":"API Error: 500"}`
	verdict := func(reason poseidonv1alpha1.VesselTurnReason, activity poseidonv1alpha1.VesselActivity) func(ves) bool {
		return func(v ves) bool { return own(v).LastTurnReason == reason && own(v).Activity == activity }
	}
	for _, tc := range []struct {
		name   string
		bodies []string
		ok     func(ves) bool
	}{
		{"busy keeps warm", []string{`{"state":"busy"}`}, func(v ves) bool {
			return own(v).Activity == poseidonv1alpha1.VesselActivityBusy && own(v).ActivitySince != nil && v.Status.LastActivityTime != nil
		}},
		{"idle lets it sleep", []string{`{"state":"idle"}`}, func(v ves) bool {
			return own(v).Activity == poseidonv1alpha1.VesselActivityIdle && v.Status.LastActivityTime == nil
		}},
		{"waiting keeps warm", []string{`{"state":"waiting"}`}, func(v ves) bool {
			return own(v).Activity == poseidonv1alpha1.VesselActivityWaiting && v.Status.LastActivityTime != nil
		}},
		{"chats stay apart", []string{`{"state":"busy","sessionKey":"chat-a"}`, `{"state":"idle","sessionKey":"chat-b"}`}, func(v ves) bool {
			return chatOf(v, "chat-a").Activity == poseidonv1alpha1.VesselActivityBusy &&
				chatOf(v, "chat-b").Activity == poseidonv1alpha1.VesselActivityIdle && own(v).Activity == ""
		}},
		{"a fork's turn leaves the own chat's", []string{`{"state":"busy"}`, `{"state":"busy","sessionKey":"chat-a"}`, `{"state":"idle","sessionKey":"chat-a"}`},
			func(v ves) bool {
				return own(v).Activity == poseidonv1alpha1.VesselActivityBusy && chatOf(v, "chat-a").Activity == poseidonv1alpha1.VesselActivityIdle
			}},
		{"another chat's verdict is its own", []string{`{"state":"idle","sessionKey":"chat-a","reason":"error","detail":"API Error: 500"}`},
			func(v ves) bool {
				return chatOf(v, "chat-a").LastTurnReason == poseidonv1alpha1.VesselTurnError && own(v).LastTurnEndedAt == nil
			}},
		{"another chat's background tasks", []string{`{"state":"idle","sessionKey":"chat-a","backgroundTasks":2}`}, func(v ves) bool {
			return chatOf(v, "chat-a").BackgroundTasks == 2 && own(v).BackgroundTasks == 0
		}},
		{"another chat's subagents", []string{`{"state":"subagent-start","sessionKey":"chat-a"}`}, func(v ves) bool {
			return chatOf(v, "chat-a").Subagents == 1 && own(v).Subagents == 0 && v.Status.LastActivityTime != nil
		}},
		{"another chat's limit", []string{`{"state":"busy","sessionKey":"chat-a"}`,
			`{"state":"idle","sessionKey":"chat-a","reason":"error","errorKind":"rate_limit"}`}, func(v ves) bool {
			return chatOf(v, "chat-a").Limit == "rate_limit" && own(v).Limit == ""
		}},
		{"a pane no chat runs in", []string{`{"state":"busy","sessionKey":"chat-gone"}`, `{"state":"subagent-start","sessionKey":"chat-gone"}`},
			func(v ves) bool {
				_, ok := v.ChatOfSession("chat-gone")
				return !ok && own(v).Activity == "" && v.Status.LastActivityTime == nil && len(v.Status.Chats) == 2
			}},
		{"idle records the verdict", []string{`{"state":"idle","reason":"error","detail":"API Error: 500 overloaded"}`}, func(v ves) bool {
			return own(v).LastTurnReason == poseidonv1alpha1.VesselTurnError && own(v).LastTurnDetail == "API Error: 500 overloaded" && own(v).LastTurnEndedAt != nil
		}},
		{"a clean finish clears the stale detail", []string{errorTurn, `{"state":"busy"}`, `{"state":"idle","reason":"completed"}`},
			func(v ves) bool {
				return own(v).LastTurnReason == poseidonv1alpha1.VesselTurnCompleted && own(v).LastTurnDetail == ""
			}},
		{"no reason keeps the record", []string{errorTurn, `{"state":"idle"}`},
			verdict(poseidonv1alpha1.VesselTurnError, poseidonv1alpha1.VesselActivityIdle)},
		{"a reasonless turn end still stamps it", []string{errorTurn, `{"state":"busy"}`, `{"state":"idle"}`},
			func(v ves) bool {
				return own(v).LastTurnReason == "" && own(v).LastTurnDetail == "" && own(v).LastTurnEndedAt != nil
			}},
		{"an unknown reason keeps the record", []string{errorTurn, `{"state":"idle","reason":"exploded"}`},
			verdict(poseidonv1alpha1.VesselTurnError, poseidonv1alpha1.VesselActivityIdle)},
		{"waiting is mid-turn, no verdict", []string{`{"state":"busy","reason":"completed"}`, `{"state":"waiting","reason":"error"}`},
			func(v ves) bool { return own(v).LastTurnReason == "" }},
		{"detail is clamped", []string{`{"state":"idle","reason":"error","detail":"` + strings.Repeat("x", maxTurnDetail*2) + `"}`},
			func(v ves) bool { return len(own(v).LastTurnDetail) == maxTurnDetail }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t, vesDashboard("cli-self", "cli-self-auth", "chat-a", "chat-b"), sec("cli-self-auth", "good-token"))
			for _, body := range tc.bodies {
				if w := serveActivity(t, h, "cli-self", body); w.Code != http.StatusNoContent {
					t.Fatalf("%s: status = %d, want 204; body=%s", body, w.Code, w.Body.String())
				}
			}
			if got := readActivity(t, h.client, "cli-self"); !tc.ok(got) {
				t.Fatalf("status = %+v", got.Status)
			}
		})
	}
}

// vesDashboard returns a Vessel annotated as a dashboard-originated chat — the
// synthetic space the chat store keys its rows under.
func vesDashboard(name, secretName string, sessionKeys ...string) *poseidonv1alpha1.Vessel {
	v := vesNoChat(name, secretName)
	v.Annotations = map[string]string{
		"poseidon.codes/chat-space":  chatsession.DashboardChatSpace,
		"poseidon.codes/chat-thread": "",
	}
	for _, k := range sessionKeys {
		v.Annotations[vessel.ChatSessionAnnotationPrefix+k] = chatsession.DashboardChatSpace + "|" + k
		v.OpenChat(k, k)
	}
	return v
}

// A turn end flips a chat unread once: not on busy, not on a hand-off to background work, not on a
// repeated report; waiting counts, a keyed report flags only its own chat, and a chatless vessel nothing.
func TestActivity_TurnEndMarksTheChatUnread(t *testing.T) {
	for _, tc := range []struct {
		name   string
		v      *poseidonv1alpha1.Vessel
		bodies []string
		want   []string
	}{
		{"once per turn end", vesDashboard("v1", "v1-auth"), []string{`{"state":"busy"}`, `{"state":"idle","backgroundTasks":1}`,
			`{"state":"busy"}`, `{"state":"idle","backgroundTasks":0}`, `{"state":"idle"}`, `{"state":"waiting"}`},
			[]string{"dashboard/v1", "dashboard/v1"}},
		{"a keyed chat", vesDashboard("v1", "v1-auth", "chat-a"), []string{`{"state":"busy","sessionKey":"chat-a"}`, `{"state":"idle","sessionKey":"chat-a"}`},
			[]string{"dashboard/chat-a"}},
		{"a chatless vessel", vesNoChat("v1", "v1-auth"), []string{`{"state":"idle"}`}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t, tc.v, sec("v1-auth", "good-token"))
			chats := &fakeTurnRecorder{}
			for _, body := range tc.bodies {
				serveActivityWith(t, h, chats, "v1", body)
			}
			if !slices.Equal(chats.turns, tc.want) {
				t.Fatalf("turns = %v, want %v", chats.turns, tc.want)
			}
		})
	}
}

// The modules hear the turn end that marks a chat unread, with the chat and whether the agent
// waits on its person, and nothing for a repeated report.
func TestActivity_TurnEndTellsModules(t *testing.T) {
	self := vesDashboard("dash-self", "dash-self-auth")
	h := newHarness(t, self, sec("dash-self-auth", "good-token"))
	ends := make(fakeTurnEnds, 4)
	chats := &fakeTurnRecorder{}
	handler := &ActivityStore{Router: h.router, Chats: chats, TurnEnds: ends}
	next := func() (moduleapi.TurnEnd, bool) {
		select {
		case ev := <-ends:
			return ev, true
		case <-time.After(2 * time.Second):
			return moduleapi.TurnEnd{}, false
		}
	}

	serveActivityTo(t, h, handler, "dash-self", `{"state":"busy"}`)
	serveActivityTo(t, h, handler, "dash-self", `{"state":"waiting"}`)
	want := moduleapi.TurnEnd{ChatID: "cht_dash-self", Title: "Fix the cap", AuthorEmail: "alex@example.com", Waiting: true}
	if ev, ok := next(); !ok || ev != want {
		t.Fatalf("waiting told %+v (heard %v), want %+v", ev, ok, want)
	}
	serveActivityTo(t, h, handler, "dash-self", `{"state":"busy"}`)
	serveActivityTo(t, h, handler, "dash-self", `{"state":"idle"}`)
	want.Waiting = false
	if ev, ok := next(); !ok || ev != want {
		t.Fatalf("idle told %+v (heard %v), want %+v", ev, ok, want)
	}
	serveActivityTo(t, h, handler, "dash-self", `{"state":"idle"}`)
	quiet := func(what string) {
		select {
		case ev := <-ends:
			t.Fatalf("%s told the modules: %+v", what, ev)
		case <-time.After(200 * time.Millisecond):
		}
	}
	quiet("a repeated idle")

	// A dashboard question tells them the chat waits; the idle of the denied tool call that follows does not.
	serveActivityTo(t, h, handler, "dash-self", `{"state":"busy"}`)
	ask := `{"questions":[{"question":"Which database?","options":[{"label":"Postgres"},{"label":"Mongo"}]}]}`
	serveQuestionTo(t, h, &QuestionHandler{Router: h.router, Activity: handler}, "dash-self", ask)
	want.Waiting = true
	if ev, ok := next(); !ok || ev != want {
		t.Fatalf("question told %+v (heard %v), want %+v", ev, ok, want)
	}
	serveActivityTo(t, h, handler, "dash-self", `{"state":"idle"}`)
	quiet("the idle after a question")
	serveActivityTo(t, h, handler, "dash-self", `{"state":"busy"}`)
	serveActivityTo(t, h, handler, "dash-self", `{"state":"idle"}`)
	want.Waiting = false
	if ev, ok := next(); !ok || ev != want {
		t.Fatalf("a later turn beside the open question told %+v (heard %v), want %+v", ev, ok, want)
	}
	chats.taint = "background"
	serveActivityTo(t, h, handler, "dash-self", `{"state":"busy"}`)
	serveActivityTo(t, h, handler, "dash-self", `{"state":"idle"}`)
	want.Unlisted = true
	if ev, ok := next(); !ok || ev != want {
		t.Fatalf("a tainted chat told %+v (heard %v), want %+v: nobody is told it finished", ev, ok, want)
	}
}

func TestActivity_SubagentsOutliveTheParentTurn(t *testing.T) {
	self := vesNoChat("cli-self", "cli-self-auth")
	h := newHarness(t, self, sec("cli-self-auth", "good-token"))

	for _, body := range []string{
		`{"state":"busy"}`,
		`{"state":"subagent-start"}`,
		`{"state":"subagent-start"}`,
		`{"state":"idle","reason":"completed"}`,
	} {
		if w := serveActivity(t, h, "cli-self", body); w.Code != http.StatusNoContent {
			t.Fatalf("%s: status = %d, want 204; body=%s", body, w.Code, w.Body.String())
		}
	}

	v := readActivity(t, h.client, "cli-self")
	if chatOf(v, ownChat).Activity != poseidonv1alpha1.VesselActivityIdle {
		t.Fatalf("activity = %q, want idle — the parent's turn did end", chatOf(v, ownChat).Activity)
	}
	if chatOf(v, ownChat).Subagents != 2 {
		t.Fatalf("subagents = %d, want 2 still in flight", chatOf(v, ownChat).Subagents)
	}
	if !v.Status.AnyBusy() {
		t.Fatal("vessel reads not-busy with two subagents in flight")
	}

	for i := range 2 {
		if w := serveActivity(t, h, "cli-self", `{"state":"subagent-stop"}`); w.Code != http.StatusNoContent {
			t.Fatalf("stop %d: status = %d, want 204", i, w.Code)
		}
	}
	v = readActivity(t, h.client, "cli-self")
	if chatOf(v, ownChat).Subagents != 0 {
		t.Fatalf("subagents = %d, want 0", chatOf(v, ownChat).Subagents)
	}
	if v.Status.AnyBusy() {
		t.Fatal("vessel still busy after every subagent finished")
	}
	if chatOf(v, ownChat).LastTurnReason != poseidonv1alpha1.VesselTurnCompleted {
		t.Fatalf("lastTurnReason = %q, want the parent's verdict untouched", chatOf(v, ownChat).LastTurnReason)
	}
}

// A Stop that hands off to a background Workflow ends the turn but not the
// work: the vessel must stay live until a later Stop reports nothing in flight.
func TestActivity_BackgroundTasksOutliveTheParentTurn(t *testing.T) {
	self := vesNoChat("cli-self", "cli-self-auth")
	h := newHarness(t, self, sec("cli-self-auth", "good-token"))

	for _, body := range []string{
		`{"state":"busy"}`,
		`{"state":"idle","reason":"completed","backgroundTasks":1}`,
	} {
		if w := serveActivity(t, h, "cli-self", body); w.Code != http.StatusNoContent {
			t.Fatalf("%s: status = %d, want 204; body=%s", body, w.Code, w.Body.String())
		}
	}
	v := readActivity(t, h.client, "cli-self")
	if chatOf(v, ownChat).Activity != poseidonv1alpha1.VesselActivityIdle {
		t.Fatalf("activity = %q, want idle — the parent's turn did end", chatOf(v, ownChat).Activity)
	}
	if !v.Status.AnyBusy() {
		t.Fatal("vessel reads not-busy with a workflow in flight")
	}
	if v.Status.LastActivityTime == nil {
		t.Fatal("handing off to background work did not refresh the idle timer")
	}

	// An idle report without the field (an older harness) leaves the count alone.
	if w := serveActivity(t, h, "cli-self", `{"state":"idle"}`); w.Code != http.StatusNoContent {
		t.Fatalf("status = %d, want 204", w.Code)
	}
	if v = readActivity(t, h.client, "cli-self"); chatOf(v, ownChat).BackgroundTasks != 1 {
		t.Fatalf("backgroundTasks = %d, want 1 left alone", chatOf(v, ownChat).BackgroundTasks)
	}

	if w := serveActivity(t, h, "cli-self", `{"state":"idle","backgroundTasks":0}`); w.Code != http.StatusNoContent {
		t.Fatalf("status = %d, want 204", w.Code)
	}
	if v = readActivity(t, h.client, "cli-self"); v.Status.AnyBusy() {
		t.Fatal("vessel still busy after the background work finished")
	}
}

// A session that reports busy or idle has left its dialog, so the relayed card goes with it; an
// AskUserQuestion card and another session's dialog stay.
func TestActivity_LeavingTheDialogDropsItsCard(t *testing.T) {
	self := vesDashboard("cli-self", "cli-self-auth", "chat-a", "chat-b")
	q := []poseidonv1alpha1.VesselQuestion{{Question: "Do you want to proceed?", Options: []poseidonv1alpha1.VesselQuestionOption{{Label: "1. Yes"}}}}
	self.Status.PendingQuestions = []poseidonv1alpha1.VesselPendingQuestion{
		{ID: "dialog-a", SessionKey: "chat-a", Questions: q, Dialog: true},
		{ID: "ask-a", SessionKey: "chat-a", Questions: q},
		{ID: "dialog-b", SessionKey: "chat-b", Questions: q, Dialog: true},
		{ID: "dialog-main", Questions: q, Dialog: true},
	}
	self.Status.Chats[ownChat] = poseidonv1alpha1.VesselChat{Activity: poseidonv1alpha1.VesselActivityWaiting,
		WaitingReason: "Do you want to proceed?", WaitingKind: poseidonv1alpha1.WaitKindDialog}
	h := newHarness(t, self, sec("cli-self-auth", "good-token"))

	if w := serveActivity(t, h, "cli-self", `{"state":"busy","sessionKey":"chat-a"}`); w.Code != http.StatusNoContent {
		t.Fatalf("chat-a busy: status = %d, want 204; body=%s", w.Code, w.Body.String())
	}
	if got := pendingIDs(readActivity(t, h.client, "cli-self")); got != "ask-a,dialog-b,dialog-main" {
		t.Fatalf("after chat-a busy, pending = %s, want ask-a,dialog-b,dialog-main", got)
	}

	if w := serveActivity(t, h, "cli-self", `{"state":"waiting"}`); w.Code != http.StatusNoContent {
		t.Fatalf("waiting: status = %d, want 204", w.Code)
	}
	if got := pendingIDs(readActivity(t, h.client, "cli-self")); got != "ask-a,dialog-b,dialog-main" {
		t.Fatalf("waiting must keep the dialog card, pending = %s", got)
	}

	if w := serveActivity(t, h, "cli-self", `{"state":"idle"}`); w.Code != http.StatusNoContent {
		t.Fatalf("idle: status = %d, want 204", w.Code)
	}
	v := readActivity(t, h.client, "cli-self")
	if got := pendingIDs(v); got != "ask-a,dialog-b" {
		t.Fatalf("after idle, pending = %s, want ask-a,dialog-b", got)
	}
	if c := chatOf(v, ownChat); c.WaitingReason != "" || c.WaitingKind != "" {
		t.Fatalf("waiting reason/kind = %q/%q, want both cleared", c.WaitingReason, c.WaitingKind)
	}
}

func pendingIDs(v poseidonv1alpha1.Vessel) string {
	ids := make([]string, 0, len(v.Status.PendingQuestions))
	for _, pq := range v.Status.PendingQuestions {
		ids = append(ids, pq.ID)
	}
	return strings.Join(ids, ",")
}

// An idle report reaches the module running the vessel's harness, which hears whether it ended the
// turn, how, and the rate limits as sent; a busy report, or another harness's vessel, reaches none.
// A limit is core's own status, set by the turn it ended and cleared when the next one starts.
func TestActivity_IdleReportReachesTheHarnessModule(t *testing.T) {
	const limits = `{"five_hour":{"used_percentage":71.5,"resets_at":1796221200}}`
	chat := moduleapi.ChatRef{Vessel: "dash-report"}
	for _, tc := range []struct {
		name      string
		harness   string
		bodies    []string
		want      []moduleapi.AgentReport
		wantLimit string
	}{
		{"a limit ends the turn", agentstest.Harness,
			[]string{`{"state":"busy"}`, `{"state":"idle","reason":"error","errorKind":"rate_limit","rateLimits":` + limits + `}`},
			[]moduleapi.AgentReport{{Chat: chat, Ended: true, Reason: "error", ErrorKind: "rate_limit", RateLimits: json.RawMessage(limits)}},
			"rate_limit"},
		{"a repeated idle has not ended it", agentstest.Harness,
			[]string{`{"state":"busy"}`, `{"state":"idle","reason":"completed"}`, `{"state":"idle"}`},
			[]moduleapi.AgentReport{{Chat: chat, Ended: true, Reason: "completed"}, {Chat: chat}}, ""},
		{"a keyed chat", agentstest.Harness, []string{`{"state":"busy","sessionKey":"chat-a"}`, `{"state":"idle","sessionKey":"chat-a"}`},
			[]moduleapi.AgentReport{{Chat: moduleapi.ChatRef{Vessel: "dash-report", SessionKey: "chat-a"}, Ended: true}}, ""},
		{"a busy report", agentstest.Harness, []string{`{"state":"busy","rateLimits":` + limits + `}`}, nil, ""},
		{"another harness's vessel", "other-cli", []string{`{"state":"busy"}`, `{"state":"idle"}`}, nil, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			self := vesDashboard("dash-report", "dash-report-auth", "chat-a")
			self.Spec.Harness = poseidonv1alpha1.VesselHarness(tc.harness)
			h := newHarness(t, self, sec("dash-report-auth", "good-token"))
			var got []moduleapi.AgentReport
			reg := agents.New()
			ids := moduleapi.AgentIDs{Harnesses: []string{agentstest.Harness}}
			if err := reg.Declare(agentstest.Module, ids, func() agents.State { return agents.Serving }); err != nil {
				t.Fatal(err)
			}
			if err := reg.AddReports(agentstest.Module, func(_ context.Context, r moduleapi.AgentReport) *moduleapi.UsageLimit {
				got = append(got, r)
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			handler := &ActivityStore{Router: h.router, Chats: &fakeTurnRecorder{}, Agents: reg}
			for _, body := range tc.bodies {
				if rec := serveActivityTo(t, h, handler, "dash-report", body); rec.Code != http.StatusNoContent {
					t.Fatalf("%s: status = %d, want 204", body, rec.Code)
				}
			}
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("reported %+v, want %+v", got, tc.want)
			}
			if limit := chatOf(readActivity(t, h.client, "dash-report"), ownChat).Limit; limit != tc.wantLimit {
				t.Fatalf("own chat limit = %q, want %q", limit, tc.wantLimit)
			}
			serveActivityTo(t, h, handler, "dash-report", `{"state":"busy"}`)
			if limit := chatOf(readActivity(t, h.client, "dash-report"), ownChat).Limit; limit != "" {
				t.Fatalf("own chat limit = %q after the next turn started, want cleared", limit)
			}
		})
	}
}

func ptr[T any](v T) *T { return &v }

// fakeNotes collects the core notes a handler posts.
type fakeNotes []string

func (f *fakeNotes) Note(_ context.Context, _ moduleapi.ChatRef, text string, _ moduleapi.ChatAction) {
	*f = append(*f, text)
}

// A limit the harness names is continued after its reset only for a window of at most a day, a reset
// inside it, an unprofiled vessel and no auto-resume within half a window; the next turn cancels it.
// A subagent that stopped on the limit does the same for its idle chat, once however many stop, and never for a
// chat whose own turn still runs.
func TestActivity_SchedulesTheLimitResume(t *testing.T) {
	now := time.Now()
	reset := now.Add(time.Hour).Truncate(time.Second)
	const handedOff = `{"state":"idle","reason":"completed","backgroundTasks":1}`
	five := &moduleapi.UsageLimit{ResetsAt: reset, Window: 5 * time.Hour}
	for _, tc := range []struct {
		name      string
		limit     *moduleapi.UsageLimit
		errorKind string
		profile   string
		resumedAt time.Time
		phase     poseidonv1alpha1.VesselPhase
		// parent is the chat's last report before a subagent stops; "" ends the chat's own turn on errorKind.
		parent string
		want   bool
	}{
		{"the 5-hour window", five, "rate_limit", "", time.Time{}, "", "", true},
		{"a window resumed a full window ago", five, "rate_limit", "", now.Add(-4 * time.Hour), "", "", true},
		{"the weekly window", &moduleapi.UsageLimit{ResetsAt: reset, Window: 7 * 24 * time.Hour}, "rate_limit", "", time.Time{}, "", "", false},
		{"a reset past its window", &moduleapi.UsageLimit{ResetsAt: now.Add(6 * time.Hour), Window: 5 * time.Hour},
			"rate_limit", "", time.Time{}, "", "", false},
		{"a reset already past", &moduleapi.UsageLimit{ResetsAt: now.Add(-time.Minute), Window: 5 * time.Hour},
			"rate_limit", "", time.Time{}, "", "", false},
		{"resumed within half a window", five, "rate_limit", "", now.Add(-time.Hour), "", "", false},
		{"a profiled vessel", five, "rate_limit", "triage", time.Time{}, "", "", false},
		{"no limit named", nil, "rate_limit", "", time.Time{}, "", "", false},
		{"a turn not ended on a limit", five, "overloaded", "", time.Time{}, "", "", false},
		{"a vessel no longer running", five, "rate_limit", "", time.Time{}, poseidonv1alpha1.VesselPhaseSleeping, "", false},
		{"a subagent of an idle chat", five, "rate_limit", "", time.Time{}, "", handedOff, true},
		{"a subagent on the weekly window", &moduleapi.UsageLimit{ResetsAt: reset, Window: 7 * 24 * time.Hour},
			"rate_limit", "", time.Time{}, "", handedOff, false},
		{"a subagent, resumed within half a window", five, "rate_limit", "", now.Add(-time.Hour), "", handedOff, false},
		{"a subagent of a profiled vessel", five, "rate_limit", "triage", time.Time{}, "", handedOff, false},
		{"a subagent that failed otherwise", five, "overloaded", "", time.Time{}, "", handedOff, false},
		{"a subagent that finished", five, "", "", time.Time{}, "", handedOff, false},
		{"a subagent of a busy chat", five, "rate_limit", "", time.Time{}, "", `{"state":"busy"}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			self := vesDashboard("dash-limit", "dash-limit-auth")
			self.Spec.Harness = agentstest.Harness
			self.Spec.Profile = tc.profile
			self.Status.Phase = cmp.Or(tc.phase, poseidonv1alpha1.VesselPhaseRunning)
			if !tc.resumedAt.IsZero() {
				at := metav1.NewTime(tc.resumedAt)
				self.Status.Chats = map[string]poseidonv1alpha1.VesselChat{ownChat: {LimitResumedAt: &at}}
			}
			h := newHarness(t, self, sec("dash-limit-auth", "good-token"))
			reg := agents.New()
			if err := reg.Declare(agentstest.Module, moduleapi.AgentIDs{Harnesses: []string{agentstest.Harness}},
				func() agents.State { return agents.Serving }); err != nil {
				t.Fatal(err)
			}
			if err := reg.AddReports(agentstest.Module, func(context.Context, moduleapi.AgentReport) *moduleapi.UsageLimit {
				return tc.limit
			}); err != nil {
				t.Fatal(err)
			}
			var notes fakeNotes
			handler := &ActivityStore{Router: h.router, Chats: &fakeTurnRecorder{}, Agents: reg, Notes: &notes}
			serveActivityTo(t, h, handler, "dash-limit", `{"state":"busy"}`)
			limitHit := func() {
				if tc.parent == "" {
					serveActivityTo(t, h, handler, "dash-limit", `{"state":"idle","reason":"error","errorKind":"`+tc.errorKind+`"}`)
					return
				}
				if err := (&EventsHandler{Activity: handler}).record(t.Context(), ptr(readActivity(t, h.client, "dash-limit")),
					harness.EventPost{Event: harness.SubagentEnded, Data: harness.EventData{Error: tc.errorKind}}); err != nil {
					t.Fatal(err)
				}
			}
			if tc.parent != "" {
				serveActivityTo(t, h, handler, "dash-limit", tc.parent)
			}
			limitHit()
			got := chatOf(readActivity(t, h.client, "dash-limit"), ownChat).LimitResumeAt
			if (got != nil) != tc.want || (len(notes) == 1) != tc.want {
				t.Fatalf("limitResumeAt = %v, notes %q; want scheduled %v", got, notes, tc.want)
			}
			if tc.want && !got.Equal(&metav1.Time{Time: reset.Add(limitResumeGrace)}) {
				t.Fatalf("limitResumeAt = %v, want the reset plus the grace", got)
			}
			limitHit()
			if again := chatOf(readActivity(t, h.client, "dash-limit"), ownChat).LimitResumeAt; (again != nil) != tc.want || (len(notes) == 1) != tc.want {
				t.Fatalf("limitResumeAt = %v, notes %q after a second report, want the first kept", again, notes)
			}
			serveActivityTo(t, h, handler, "dash-limit", `{"state":"busy"}`)
			if got := chatOf(readActivity(t, h.client, "dash-limit"), ownChat).LimitResumeAt; got != nil {
				t.Fatalf("limitResumeAt = %v after the next turn started, want cleared", got)
			}
		})
	}
}

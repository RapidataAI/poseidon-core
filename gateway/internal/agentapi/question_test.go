package agentapi

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"
)

func serveQuestion(t *testing.T, h *testHarness, vesselName, body string) *httptest.ResponseRecorder {
	t.Helper()
	return serveQuestionTo(t, h, &QuestionHandler{Router: h.router}, vesselName, body)
}

func serveQuestionTo(t *testing.T, h *testHarness, handler *QuestionHandler, vesselName, body string) *httptest.ResponseRecorder {
	t.Helper()
	mux := h.auth.Middleware(http.HandlerFunc(handler.HandleQuestion))

	r := httptest.NewRequest(http.MethodPost, "/agent/question", strings.NewReader(body))
	r.Header.Set("Authorization", "Bearer good-token")
	r.Header.Set(VesselHeader, vesselName)
	r.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, r)
	return w
}

func TestQuestion_RecordsAndWaits(t *testing.T) {
	self := vesNoChat("cli-self", "cli-self-auth")
	h := newHarness(t, self, sec("cli-self-auth", "good-token"))

	body := `{"questions":[{"question":"Which database?","header":"Database","options":[{"label":"Postgres","description":"relational"},{"label":"Mongo"}]}]}`
	w := serveQuestion(t, h, "cli-self", body)
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body=%s", w.Code, w.Body.String())
	}

	v := readActivity(t, h.client, "cli-self")
	if len(v.Status.PendingQuestions) != 1 {
		t.Fatalf("pendingQuestions = %d, want 1", len(v.Status.PendingQuestions))
	}
	pq := v.Status.PendingQuestions[0]
	if pq.ID == "" {
		t.Fatal("pending question missing id")
	}
	if len(pq.Questions) != 1 || pq.Questions[0].Question != "Which database?" {
		t.Fatalf("question not recorded: %+v", pq.Questions)
	}
	if len(pq.Questions[0].Options) != 2 || pq.Questions[0].Options[0].Label != "Postgres" {
		t.Fatalf("options not recorded: %+v", pq.Questions[0].Options)
	}
	// The handler owns the waiting transition (the intercept hook replaced the
	// activity-waiting arm), with the first question mirrored as the reason.
	if c := chatOf(v, ownChat); c.Activity != poseidonv1alpha1.VesselActivityWaiting || c.WaitingReason != "Which database?" {
		t.Fatalf("own chat = %q/%q, want waiting on the question text", c.Activity, c.WaitingReason)
	}
	// Ask-and-stop: the pod is meant to sleep, so we must NOT keep it warm.
	if v.Status.LastActivityTime != nil {
		t.Fatal("question must not refresh lastActivityTime (it should let the pod sleep)")
	}
}

func TestQuestion_DedupesReask(t *testing.T) {
	self := vesNoChat("cli-self", "cli-self-auth")
	h := newHarness(t, self, sec("cli-self-auth", "good-token"))

	body := `{"questions":[{"question":"Proceed?","options":[{"label":"Yes"},{"label":"No"}]}]}`
	w1 := serveQuestion(t, h, "cli-self", body)
	w2 := serveQuestion(t, h, "cli-self", body)
	if w1.Code != http.StatusOK || w2.Code != http.StatusOK {
		t.Fatalf("statuses = %d, %d, want 200", w1.Code, w2.Code)
	}
	if w1.Body.String() != w2.Body.String() {
		t.Fatalf("re-ask returned a new id: %s vs %s", w1.Body.String(), w2.Body.String())
	}
	v := readActivity(t, h.client, "cli-self")
	if len(v.Status.PendingQuestions) != 1 {
		t.Fatalf("pendingQuestions = %d, want 1 (re-ask must not stack)", len(v.Status.PendingQuestions))
	}

	w3 := serveQuestion(t, h, "cli-self", `{"questions":[{"question":"Proceed?","options":[{"label":"Yes","preview":"ships"},{"label":"No"}]}]}`)
	if w3.Body.String() != w1.Body.String() {
		t.Fatalf("re-ask with a preview returned a new id: %s", w3.Body.String())
	}
	v = readActivity(t, h.client, "cli-self")
	if got := v.Status.PendingQuestions[0].Questions[0].Options[0].Preview; got != "ships" {
		t.Fatalf("preview after re-ask = %q, want the refreshed one", got)
	}
}

// A question is scoped to the chat its pane runs; a pane no chat runs in is refused and records nothing.
func TestQuestion_PerSessionScoped(t *testing.T) {
	self := vesDashboard("cli-self", "cli-self-auth", "chat-a")
	h := newHarness(t, self, sec("cli-self-auth", "good-token"))

	if w := serveQuestion(t, h, "cli-self", `{"sessionKey":"chat-a","questions":[{"question":"A?"}]}`); w.Code != http.StatusOK {
		t.Fatalf("chat-a: status %d", w.Code)
	}
	if w := serveQuestion(t, h, "cli-self", `{"sessionKey":"chat-gone","questions":[{"question":"B?"}]}`); w.Code == http.StatusOK {
		t.Fatal("a question from a pane no chat runs in was recorded")
	}
	v := readActivity(t, h.client, "cli-self")
	if len(v.Status.PendingQuestions) != 1 || v.Status.PendingQuestions[0].SessionKey != "chat-a" {
		t.Fatalf("pending question not scoped to chat-a: %+v", v.Status.PendingQuestions)
	}
	if c := chatOf(v, "chat-a"); c.Activity != poseidonv1alpha1.VesselActivityWaiting || c.WaitingReason != "A?" {
		t.Fatalf("chat-a = %q/%q, want waiting on the question", c.Activity, c.WaitingReason)
	}
	if c := chatOf(v, ownChat); c.Activity != "" {
		t.Fatalf("own chat activity = %q, want untouched", c.Activity)
	}
}

func TestQuestion_RejectsEmpty(t *testing.T) {
	self := vesNoChat("cli-self", "cli-self-auth")
	h := newHarness(t, self, sec("cli-self-auth", "good-token"))

	for _, body := range []string{`{"questions":[]}`, `{"questions":[{"question":"  "}]}`, `not json`} {
		if w := serveQuestion(t, h, "cli-self", body); w.Code != http.StatusBadRequest {
			t.Fatalf("body %q returned %d, want 400", body, w.Code)
		}
	}
	if v := readActivity(t, h.client, "cli-self"); len(v.Status.PendingQuestions) != 0 {
		t.Fatal("rejected requests must not record a pending question")
	}
}

func TestSanitizeQuestions_Previews(t *testing.T) {
	opts := func(previews ...string) []poseidonv1alpha1.VesselQuestion {
		q := poseidonv1alpha1.VesselQuestion{Question: "Which?"}
		for i, p := range previews {
			q.Options = append(q.Options, poseidonv1alpha1.VesselQuestionOption{Label: string(rune('a' + i)), Preview: p})
		}
		return []poseidonv1alpha1.VesselQuestion{q}
	}
	big := strings.Repeat("x", maxPreviewText+100)
	for _, tc := range []struct {
		name string
		in   []string
		want []int
	}{
		{"kept and right-trimmed", []string{"```diff\n+a\n```\n\n"}, []int{len("```diff\n+a\n```")}},
		{"clamped per option", []string{big}, []int{maxPreviewText}},
		{"ask budget runs out", []string{big, big, big, big, big}, []int{maxPreviewText, maxPreviewText, maxPreviewText, maxPreviewText, 0}},
		{"never splits a rune", []string{strings.Repeat("x", maxPreviewText-1) + "✓"}, []int{maxPreviewText - 1}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out := sanitizeQuestions(opts(tc.in...))
			for i, w := range tc.want {
				if got := len(out[0].Options[i].Preview); got != w {
					t.Errorf("option %d preview len = %d, want %d", i, got, w)
				}
			}
		})
	}
}

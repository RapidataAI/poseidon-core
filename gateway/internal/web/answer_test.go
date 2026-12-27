package web

import (
	"context"
	"net/http"
	"strings"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"
	"github.com/RapidataAI/poseidon-core/gateway/internal/vessel"
)

// newAnswerHandler is newChatHandler with the backing client returned for CR assertions.
func newAnswerHandler(t *testing.T, vessels ...*poseidonv1alpha1.Vessel) (*Handler, client.Client) {
	t.Helper()
	return newWebTest(t, withVesselStatus(), withVessels(vessels...), withRouter())
}

func vesselWithQuestion(name string, pq poseidonv1alpha1.VesselPendingQuestion) *poseidonv1alpha1.Vessel {
	v := cliVessel(name, poseidonv1alpha1.VesselPhaseRunning)
	if chat, ok := v.ChatOfSession(pq.SessionKey); ok {
		v.SetActivity(chat, poseidonv1alpha1.VesselActivityWaiting, metav1.Now())
		v.SetWaitingReason(chat, pq.Questions[0].Question, "")
	}
	v.Status.PendingQuestions = []poseidonv1alpha1.VesselPendingQuestion{pq}
	return v
}

func TestAnswer_EnqueuesAndRemovesQuestion(t *testing.T) {
	pq := poseidonv1alpha1.VesselPendingQuestion{
		ID: "q1",
		Questions: []poseidonv1alpha1.VesselQuestion{{
			Question: "Which database?",
			Header:   "Database",
			Options:  []poseidonv1alpha1.VesselQuestionOption{{Label: "Postgres"}, {Label: "Mongo"}},
		}},
	}
	h, c := newAnswerHandler(t, vesselWithQuestion("session-1", pq))

	rr := post(t, h, "/api/sessions/session-1/answer", `{"questionId":"q1","responses":[{"selected":["Postgres"],"other":"with pgvector"}]}`)
	if rr.Code != http.StatusAccepted {
		t.Fatalf("status = %d, want 202; body=%s", rr.Code, rr.Body.String())
	}

	var v poseidonv1alpha1.Vessel
	if err := c.Get(context.Background(), client.ObjectKey{Namespace: "poseidon", Name: "session-1"}, &v); err != nil {
		t.Fatalf("get: %v", err)
	}
	if len(v.Status.PendingPrompts) != 1 {
		t.Fatalf("PendingPrompts = %+v, want 1", v.Status.PendingPrompts)
	}
	if v.Status.PendingPrompts[0].Source != "answer" {
		t.Fatalf("source = %q, want answer", v.Status.PendingPrompts[0].Source)
	}
	if !strings.Contains(v.Status.PendingPrompts[0].Prompt, "Database → Postgres — note: with pgvector") {
		t.Fatalf("delivered prompt missing the answer: %q", v.Status.PendingPrompts[0].Prompt)
	}
	if len(v.Status.PendingQuestions) != 0 {
		t.Fatalf("pending question not removed: %+v", v.Status.PendingQuestions)
	}
	if c, _ := v.Chat(ownChat); c.WaitingReason != "" {
		t.Fatalf("waiting reason not cleared: %q", c.WaitingReason)
	}
}

// A dismissed question drops out of the session response, and a later ask brings back only itself.
func TestVesselToResponse_DismissedQuestionSuppressed(t *testing.T) {
	pq := poseidonv1alpha1.VesselPendingQuestion{
		ID:        "q1",
		Questions: []poseidonv1alpha1.VesselQuestion{{Question: "Which database?"}},
	}
	v := vesselWithQuestion("session-1", pq)

	if got := vesselToResponse(v, true); len(got.PendingQuestions) != 1 {
		t.Fatalf("undismissed: PendingQuestions = %d, want 1", len(got.PendingQuestions))
	}

	v.Annotations = map[string]string{vessel.QuestionDismissAnnotation: "q:q1"}
	if got := vesselToResponse(v, true); len(got.PendingQuestions) != 0 {
		t.Fatalf("dismissed: PendingQuestions = %d, want 0", len(got.PendingQuestions))
	}

	v.Status.PendingQuestions = append(v.Status.PendingQuestions, poseidonv1alpha1.VesselPendingQuestion{
		ID:        "q2",
		Questions: []poseidonv1alpha1.VesselQuestion{{Question: "Which region?"}},
	})
	if got := vesselToResponse(v, true); len(got.PendingQuestions) != 1 || got.PendingQuestions[0].ID != "q2" {
		t.Fatalf("new ask: PendingQuestions = %+v, want only q2", got.PendingQuestions)
	}
}

// A relayed dialog is answered in the pane, so the click must become a
// SelectOption entry at the option's captured index — never a follow-up prompt,
// which a blocked process would not read.
func TestAnswer_DialogEnqueuesSelectionByIndex(t *testing.T) {
	pq := poseidonv1alpha1.VesselPendingQuestion{
		ID:     "q1",
		Dialog: true,
		Questions: []poseidonv1alpha1.VesselQuestion{{
			Question: "Fable 5.1 now uses usage credits",
			Header:   "Fable 5.1 now uses usage credits",
			Options: []poseidonv1alpha1.VesselQuestionOption{
				{Label: "Switch to Sonnet 5 and continue"},
				{Label: "Request usage credits from your admin"},
			},
		}},
	}
	h, _ := newAnswerHandler(t, vesselWithQuestion("session-1", pq))

	rr := post(t, h, "/api/sessions/session-1/answer",
		`{"questionId":"q1","responses":[{"selected":["Request usage credits from your admin"]}]}`)
	if rr.Code != http.StatusAccepted {
		t.Fatalf("status = %d, want 202; body=%s", rr.Code, rr.Body.String())
	}
	got := readVessel(t, h, "session-1").Status.PendingPrompts
	if len(got) != 1 || got[0].Prompt != "" || got[0].SelectOption == nil || *got[0].SelectOption != 1 {
		t.Fatalf("PendingPrompts = %+v, want SelectOption=1", got)
	}
}

// A missing question id, an unknown question (409) and a dialog label never offered (no cursor
// position to map it to) are refused and deliver nothing.
func TestAnswer_Refusals(t *testing.T) {
	plain := poseidonv1alpha1.VesselPendingQuestion{ID: "q1", Questions: []poseidonv1alpha1.VesselQuestion{{Question: "Which database?"}}}
	dialog := poseidonv1alpha1.VesselPendingQuestion{ID: "q1", Dialog: true, Questions: []poseidonv1alpha1.VesselQuestion{{
		Question: "Fable 5.1 now uses usage credits",
		Options:  []poseidonv1alpha1.VesselQuestionOption{{Label: "Switch to Sonnet 5 and continue"}},
	}}}
	for _, tc := range []struct {
		name string
		pq   poseidonv1alpha1.VesselPendingQuestion
		body string
		want int
	}{
		{"no question id", plain, `{"responses":[]}`, http.StatusBadRequest},
		{"unknown question", plain, `{"questionId":"nope","responses":[{"selected":["x"]}]}`, http.StatusConflict},
		{"dialog label never offered", dialog, `{"questionId":"q1","responses":[{"other":"something else entirely"}]}`, http.StatusBadRequest},
	} {
		h, _ := newAnswerHandler(t, vesselWithQuestion("session-1", tc.pq))
		if rr := post(t, h, "/api/sessions/session-1/answer", tc.body); rr.Code != tc.want {
			t.Fatalf("%s: status = %d, want %d; body=%s", tc.name, rr.Code, tc.want, rr.Body.String())
		}
		if got := readVessel(t, h, "session-1").Status.PendingPrompts; len(got) != 0 {
			t.Fatalf("%s: nothing should be delivered: %+v", tc.name, got)
		}
	}
}

// A relayed dialog is answered inside a turn that never ended, so no hook flips
// the chat back to busy — the answer has to, on the chat whose pane asked. A plain
// dashboard question keeps waiting: its answer prompt's UserPromptSubmit does that on delivery.
func TestAnswer_DialogResumesActivity(t *testing.T) {
	dialogOpts := []poseidonv1alpha1.VesselQuestionOption{
		{Label: "Switch to Sonnet 5 and continue"},
		{Label: "Continue with Fable 5.1"},
	}
	for _, tc := range []struct {
		name         string
		pq           poseidonv1alpha1.VesselPendingQuestion
		body         string
		asking       string
		want         poseidonv1alpha1.VesselActivity
		ownStaysIdle bool
	}{
		{"own chat's dialog", poseidonv1alpha1.VesselPendingQuestion{ID: "q1", Dialog: true,
			Questions: []poseidonv1alpha1.VesselQuestion{{Question: "Fable 5.1 now uses usage credits", Options: dialogOpts}}},
			`{"questionId":"q1","responses":[{"selected":["Continue with Fable 5.1"]}]}`, ownChat, poseidonv1alpha1.VesselActivityBusy, false},
		{"another chat's dialog", poseidonv1alpha1.VesselPendingQuestion{ID: "q1", Dialog: true, SessionKey: otherPane,
			Questions: []poseidonv1alpha1.VesselQuestion{{Question: "Fable 5.1 now uses usage credits", Options: dialogOpts}}},
			`{"questionId":"q1","responses":[{"selected":["Continue with Fable 5.1"]}]}`, otherChat, poseidonv1alpha1.VesselActivityBusy, true},
		{"plain question stays waiting", poseidonv1alpha1.VesselPendingQuestion{ID: "q1",
			Questions: []poseidonv1alpha1.VesselQuestion{{Question: "Which database?", Options: []poseidonv1alpha1.VesselQuestionOption{{Label: "Postgres"}}}}},
			`{"questionId":"q1","responses":[{"selected":["Postgres"]}]}`, ownChat, poseidonv1alpha1.VesselActivityWaiting, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			v := cliVessel("session-1", poseidonv1alpha1.VesselPhaseRunning)
			v.OpenChat(otherChat, otherPane)
			v.SetActivity(ownChat, poseidonv1alpha1.VesselActivityIdle, metav1.Now())
			v.Status.PendingQuestions = []poseidonv1alpha1.VesselPendingQuestion{tc.pq}
			v.SetActivity(tc.asking, poseidonv1alpha1.VesselActivityWaiting, metav1.Now())
			kind := ""
			if tc.pq.Dialog {
				kind = poseidonv1alpha1.WaitKindDialog
			}
			v.SetWaitingReason(tc.asking, tc.pq.Questions[0].Question, kind)
			h, _ := newAnswerHandler(t, v)

			if rr := post(t, h, "/api/sessions/session-1/answer", tc.body); rr.Code != http.StatusAccepted {
				t.Fatalf("status = %d, want 202; body=%s", rr.Code, rr.Body.String())
			}
			got := readVessel(t, h, "session-1")
			c, _ := got.Chat(tc.asking)
			if c.Activity != tc.want || c.WaitingReason != "" || (tc.want == poseidonv1alpha1.VesselActivityBusy && c.WaitingKind != "") {
				t.Fatalf("asking chat = %+v, want %s with no reason", c, tc.want)
			}
			if tc.want == poseidonv1alpha1.VesselActivityBusy && (c.LastActive == nil || got.Status.LastActivityTime == nil) {
				t.Fatalf("heartbeats not stamped: lastActive=%v lastActivityTime=%v", c.LastActive, got.Status.LastActivityTime)
			}
			if own, _ := got.Chat(ownChat); tc.ownStaysIdle && own.Activity != poseidonv1alpha1.VesselActivityIdle {
				t.Fatalf("own chat activity = %q, must stay idle", own.Activity)
			}
		})
	}
}

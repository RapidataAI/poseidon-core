package web

import (
	"errors"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"
	"github.com/RapidataAI/poseidon-core/gateway/internal/authz/authztest"
	"github.com/RapidataAI/poseidon-core/gateway/internal/chatstore"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
)

// TestPersonPointIntegration: a client acting for a person reaches a chat exactly as far as
// that person's own grant does, never on the admin role alone, and leaves human-only steps alone.
func TestPersonPointIntegration(t *testing.T) {
	h, c := newWebTest(t, withVesselStatus())
	ctx := t.Context()
	const name = "ves-person-point"
	owner, collab, viewer := testUserID("pp-owner@example.com"), testUserID("pp-collab@example.com"), testUserID("pp-viewer@example.com")
	stranger, shut := testUserID("pp-stranger@example.com"), testUserID("pp-norole@example.com")
	admin := testUserID(harnessAdmin)
	people := authztest.New(h.chatStore, harnessAdmin)
	people.SetRoles("pp-norole@example.com")
	policy := people.Service()
	h.authzPolicy = &policy
	chatID, err := h.chatStore.EnsureChatOnVessel(ctx, owner, chatstore.SourceDashboard, name, name, "Person point")
	if err != nil {
		t.Fatal(err)
	}
	// The person shut out by their role holds a collaborator share, so only the platform check refuses them.
	for id, role := range map[string]string{collab: chatstore.ShareCollaborator, viewer: chatstore.ShareViewer,
		shut: chatstore.ShareCollaborator} {
		if ok, err := h.chatStore.ShareChatWith(ctx, chatID, owner, id, role); err != nil || !ok {
			t.Fatalf("share %s: %v %v", role, ok, err)
		}
	}
	v := cliVessel(name, poseidonv1alpha1.VesselPhaseRunning)
	v.Spec.Chat, v.Spec.OwnerID = chatID, owner
	v.SetActivity(chatID, poseidonv1alpha1.VesselActivityWaiting, metav1.Now())
	v.Status.PendingQuestions = []poseidonv1alpha1.VesselPendingQuestion{
		{ID: "q-ask", Questions: []poseidonv1alpha1.VesselQuestion{{Question: "Which database?", Header: "Database",
			Options: []poseidonv1alpha1.VesselQuestionOption{{Label: "Postgres"}, {Label: "Mongo"}}}}},
		{ID: "q-dialog", Dialog: true, Questions: []poseidonv1alpha1.VesselQuestion{{Question: "Allow Bash?",
			Options: []poseidonv1alpha1.VesselQuestionOption{{Label: "Yes"}, {Label: "No"}}}}},
	}
	if err := c.Create(ctx, v); err != nil {
		t.Fatal(err)
	}
	if err := c.Status().Update(ctx, v); err != nil {
		t.Fatal(err)
	}
	p := h.CorePerson()

	for _, tc := range []struct {
		name               string
		user               string
		open, send, finish error
	}{
		{"owner", owner, nil, nil, nil},
		{"collaborator", collab, nil, nil, moduleapi.ErrNoAccess},
		{"viewer", viewer, nil, moduleapi.ErrViewOnly, moduleapi.ErrNoAccess},
		{"stranger", stranger, moduleapi.ErrNoAccess, moduleapi.ErrNoAccess, moduleapi.ErrNoAccess},
		{"admin without a share", admin, moduleapi.ErrNoAccess, moduleapi.ErrNoAccess, moduleapi.ErrNoAccess},
		{"no role, with a share", shut, moduleapi.ErrNoAccess, moduleapi.ErrNoAccess, moduleapi.ErrNoAccess},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := p.Chat(ctx, tc.user, chatID)
			if !errors.Is(err, tc.open) && err != tc.open {
				t.Fatalf("Chat = %v, want %v", err, tc.open)
			}
			if err == nil && (len(got.Questions) != 2 || got.State != "you") {
				t.Fatalf("Chat = %+v, want state you with both open questions", got)
			}
			if err := p.Interrupt(ctx, tc.user, chatID); !errors.Is(err, tc.send) && err != tc.send {
				t.Fatalf("Interrupt = %v, want %v", err, tc.send)
			}
			if err := p.MarkDone(ctx, tc.user, chatID, false); !errors.Is(err, tc.finish) && err != tc.finish {
				t.Fatalf("MarkDone = %v, want %v", err, tc.finish)
			}
		})
	}

	for _, tc := range []struct {
		name, question string
		want           error
	}{
		{"a relayed dialog stays the dashboard's", "q-dialog", moduleapi.ErrNeedsDashboard},
		{"an unknown question", "q-other", moduleapi.ErrQuestionGone},
		{"the open question", "q-ask", nil},
		{"the same question twice", "q-ask", moduleapi.ErrQuestionGone},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := p.Answer(ctx, collab, chatID, tc.question, []moduleapi.QuestionResponse{{Selected: []string{"Postgres"}}}, "A dot")
			if !errors.Is(err, tc.want) && err != tc.want {
				t.Fatalf("Answer = %v, want %v", err, tc.want)
			}
		})
	}
	var got poseidonv1alpha1.Vessel
	if err := c.Get(ctx, client.ObjectKey{Namespace: "poseidon", Name: name}, &got); err != nil {
		t.Fatal(err)
	}
	var answers, interrupts int
	for _, q := range got.Status.PendingPrompts {
		switch {
		case q.Source == "answer":
			answers++
		case q.Interrupt:
			interrupts++
		}
	}
	if answers != 1 || interrupts != 2 || len(got.Status.PendingQuestions) != 1 {
		t.Fatalf("queue = %+v, questions = %+v; want one answer, the owner's and collaborator's interrupts, the dialog left",
			got.Status.PendingPrompts, got.Status.PendingQuestions)
	}
	msgs, err := p.Messages(ctx, owner, chatID, 0, 10)
	if err != nil || len(msgs) != 1 || msgs[0].Origin != chatstore.OriginMCP || msgs[0].Sender != "A dot" || msgs[0].AuthorID != collab {
		t.Fatalf("Messages = %+v, %v; want the collaborator's answer through A dot", msgs, err)
	}

	got.Status.PendingQuestions = nil
	got.UpdateChat(chatID, func(c *poseidonv1alpha1.VesselChat) bool { c.WaitingKind = poseidonv1alpha1.WaitKindPlan; return true })
	if err := c.Status().Update(ctx, &got); err != nil {
		t.Fatal(err)
	}
	if err := p.Prompt(ctx, owner, chatID, "go ahead", "A dot"); !errors.Is(err, moduleapi.ErrNeedsDashboard) {
		t.Fatalf("Prompt on a plan wait = %v, want ErrNeedsDashboard", err)
	}
}

package agentapi

import (
	"context"
	"strings"
	"testing"

	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"
	"github.com/RapidataAI/poseidon-core/gateway/internal/chatstore"
	gwpacks "github.com/RapidataAI/poseidon-core/gateway/internal/packs"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
)

type fakePrompts struct{ got []string }

func (f *fakePrompts) EnqueuePanePrompt(_ context.Context, name, key, prompt, source string) error {
	f.got = append(f.got, name+"|"+key+"|"+source+"|"+prompt)
	return nil
}

// Each decision wakes the proposing chat with a prompt its relay drops, and leaves a note there.
func TestPackDecisionsTellTheProposingChat(t *testing.T) {
	for _, tc := range []struct {
		state, author, kind, prompt string
		noteRev                     int64
	}{
		{gwpacks.StateApproved, "riley@example.com", chatstore.ActionPackApproved, "was approved by riley@example.com and is live as revision 9. Sessions started from now on load it.", 9},
		{gwpacks.StateApproved, "manuel@example.com", chatstore.ActionPackApproved, "load it. Tell manuel@example.com.", 9},
		{gwpacks.StateRejected, "riley@example.com", chatstore.ActionPackRejected, "was rejected by riley@example.com. Nothing changed. Their reason: too broad", 5},
		{gwpacks.StateOutdated, "riley@example.com", chatstore.ActionPackOutdated, "could not be applied", 5},
	} {
		prompts, rec := &fakePrompts{}, &fakeActions{}
		v := vesForked("ves-p", "secret", "chat-p")
		d := &PackDecisions{Chats: &ChatPoint{Prompts: prompts, Rec: rec,
			Vessel: func(context.Context, string) (*poseidonv1alpha1.Vessel, error) { return v, nil }}}
		p := gwpacks.Revision{Pack: "user/riley", Rev: 5, State: tc.state, AuthorID: "id-" + tc.author, AuthorEmail: tc.author,
			Vessel: "ves-p", SessionKey: "chat-p"}
		d.tell(context.Background(), p, gwpacks.Revision{Rev: 9},
			moduleapi.Person{ID: "id-riley@example.com", Email: "riley@example.com"}, "too broad")
		if len(prompts.got) != 1 || !strings.HasPrefix(prompts.got[0], "ves-p|chat-p|"+PackDecisionRelay+"|") ||
			!strings.Contains(prompts.got[0], tc.prompt) || strings.Contains(prompts.got[0], "Tell") != (tc.author != "riley@example.com") {
			t.Errorf("%s: prompts = %q", tc.state, prompts.got)
		}
		if prompt := prompts.got[0][strings.LastIndex(prompts.got[0], "|")+1:]; !IsPackDecisionPrompt(prompt) {
			t.Errorf("%s: the relay does not recognise %q", tc.state, prompt)
		}
		if len(rec.got) != 1 || rec.got[0].action != (chatstore.MsgAction{Kind: tc.kind, Pack: "user/riley", Rev: tc.noteRev}) {
			t.Errorf("%s: notes = %+v", tc.state, rec.got)
		}
	}
}

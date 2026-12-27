package agentapi

import (
	"context"
	"testing"

	"github.com/RapidataAI/poseidon-core/gateway/internal/chatstore"
)

type recordedAction struct {
	key    string
	text   string
	action chatstore.MsgAction
}

type fakeActions struct{ got []recordedAction }

func (f *fakeActions) AppendAction(_ context.Context, source, key, text string, a chatstore.MsgAction) error {
	f.got = append(f.got, recordedAction{key: source + "|" + key, text: text, action: a})
	return nil
}

func TestRecordAction_ResolvesTheCallingChat(t *testing.T) {
	rec := &fakeActions{}
	v := vesForked("ves-act", "secret", "chat-act")
	a := chatstore.MsgAction{Kind: chatstore.ActionPackPublish, Pack: "team/x", Rev: 3}
	recordAction(context.Background(), rec, v, "chat-act", "note", a)
	recordAction(context.Background(), rec, v, "", "untracked", a)
	recordAction(context.Background(), nil, v, "chat-act", "nil recorder", a)
	if len(rec.got) != 1 || rec.got[0].key != chatstore.SourceDashboard+"|chat-act" || rec.got[0].action != a {
		t.Fatalf("got %+v, want one note in the dashboard chat", rec.got)
	}
}

func TestPackNote(t *testing.T) {
	body := "x"
	got := packNote("Proposed a change to `%s` (proposal %d)", "team/payments", 7, " stop waiting for approval ", map[string]*string{
		"skills/add-payment-provider/SKILL.md": &body,
		"rules/rules.md":                       &body,
		"skills/old/SKILL.md":                  nil,
	})
	want := "Proposed a change to `team/payments` (proposal 7): stop waiting for approval\n\n" +
		"`rules/rules.md` · `skills/add-payment-provider/SKILL.md` · `skills/old/SKILL.md` (deleted)"
	if got != want {
		t.Errorf("note =\n%s\nwant\n%s", got, want)
	}

	many := map[string]*string{}
	for _, p := range []string{"a", "b", "c", "d", "e", "f", "g"} {
		many[p] = &body
	}
	if got := packNote("Published `%s` r%d", "user/riley", 2, "", many); got != "Published `user/riley` r2\n\n`a` · `b` · `c` · `d` · `e` · and 2 more" {
		t.Errorf("capped note = %q", got)
	}
}

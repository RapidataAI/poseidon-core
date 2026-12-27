package chatstore

import (
	"context"
	"testing"

	"github.com/RapidataAI/poseidon-core/gateway/internal/db/dbtest"
)

func TestChatAccessRequestLifecycleIntegration(t *testing.T) {
	ctx := context.Background()
	database := dbtest.OpenDB(t)
	s := New(database)

	const owner, asker, other = "areq-owner@example.com", "areq-asker@example.com", "areq-other@example.com"
	ids := map[string]string{}
	for _, e := range []string{owner, asker, other} {
		id, err := s.EnsureUser(ctx, e, "Name "+e)
		if err != nil {
			t.Fatal(err)
		}
		ids[e] = id
	}
	const vessel = "session-areq-test"
	chatID, err := s.EnsureChatBySourceKey(ctx, ids[owner], SourceDashboard, vessel, "Secret plans")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := database.Pool.Exec(ctx, "DELETE FROM chat_members WHERE chat_id = $1", chatID); err != nil {
		t.Fatal(err)
	}
	rec, _, err := s.ChatByRouteID(ctx, vessel)
	if err != nil {
		t.Fatal(err)
	}

	pending := func() []AccessRequest {
		t.Helper()
		got, err := s.AccessRequestsForAuthor(ctx, idOfEmail(t, s, owner))
		if err != nil {
			t.Fatal(err)
		}
		var mine []AccessRequest
		for _, r := range got {
			if r.ChatID == chatID {
				mine = append(mine, r)
			}
		}
		return mine
	}

	if created, err := s.RequestChatAccess(ctx, rec, idOfEmail(t, s, asker)); err != nil || !created {
		t.Fatalf("first request: created=%v err=%v", created, err)
	}
	if created, err := s.RequestChatAccess(ctx, rec, idOfEmail(t, s, asker)); err != nil || created {
		t.Fatalf("a repeat request must not count as new: created=%v err=%v", created, err)
	}
	if created, err := s.RequestChatAccess(ctx, rec, idOfEmail(t, s, other)); err != nil || !created {
		t.Fatalf("second asker: created=%v err=%v", created, err)
	}
	got := pending()
	if len(got) != 2 {
		t.Fatalf("pending = %+v, want both askers", got)
	}
	if got[0].ChatTitle != "Secret plans" || got[0].VesselName != vessel || got[0].Requester.Name == "" {
		t.Errorf("request row = %+v", got[0])
	}
	if others, _ := s.AccessRequestsForAuthor(ctx, idOfEmail(t, s, asker)); len(others) != 0 {
		t.Errorf("an asker's own Inbox must not list their ask: %+v", others)
	}

	if ok, err := s.DeclineChatAccess(ctx, chatID, idOfEmail(t, s, asker), idOfEmail(t, s, other)); err != nil || ok {
		t.Fatalf("only the author may decline: ok=%v err=%v", ok, err)
	}
	if ok, err := s.ShareChatWith(ctx, chatID, idOfEmail(t, s, owner), idOfEmail(t, s, asker), ShareCollaborator); err != nil || !ok {
		t.Fatalf("share: ok=%v err=%v", ok, err)
	}
	if ok, err := s.DeclineChatAccess(ctx, chatID, idOfEmail(t, s, owner), idOfEmail(t, s, other)); err != nil || !ok {
		t.Fatalf("decline: ok=%v err=%v", ok, err)
	}
	if got := pending(); len(got) != 0 {
		t.Fatalf("sharing and declining must clear both asks, still pending: %+v", got)
	}
}

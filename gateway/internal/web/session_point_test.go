package web

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"
	"github.com/RapidataAI/poseidon-core/gateway/internal/maintenance"
	"github.com/RapidataAI/poseidon-core/pkg/chatsession"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
)

// Cards renders a module's refs as core's session JSON: overlays applied, the record's
// own keys kept only when its module declared them, NeedsYou from core's inbox rule.
func TestCoreSessionsCards(t *testing.T) {
	asking := taggedVessel("session-asking", "ui")
	asking.Status.PendingQuestions = []poseidonv1alpha1.VesselPendingQuestion{{ID: "q1",
		Questions: []poseidonv1alpha1.VesselQuestion{{Question: "Ship it?"}}}}
	failed := taggedVessel("session-failed")
	failed.Status.Phase = poseidonv1alpha1.VesselPhaseFailed
	h := newTestHandler(t, asking, failed)
	core := h.CoreSessions()
	ctx := context.Background()

	cards, err := core.Cards(ctx, "board", moduleapi.Viewer{}, []moduleapi.CardRef{
		{Vessel: "session-asking"},
		{Vessel: "session-failed"},
		{Vessel: "session-gone"},
		{Record: &moduleapi.RecordCard{ItemID: "item-1", Title: "a todo", Status: "todo",
			Owner: moduleapi.Person{Email: "o@example.com"}, CreatedAt: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC),
			Extra: map[string]any{"priority": 2, "notMine": true}}},
	}, moduleapi.CardOptions{RecordItemIDs: true})
	if err != nil || len(cards) != 4 {
		t.Fatalf("cards = %+v, %v", cards, err)
	}
	if !cards[0].NeedsYou || !cards[1].NeedsYou || cards[2].NeedsYou || cards[3].NeedsYou {
		t.Fatalf("needsYou = %v %v %v %v", cards[0].NeedsYou, cards[1].NeedsYou, cards[2].NeedsYou, cards[3].NeedsYou)
	}
	var first, record map[string]any
	if json.Unmarshal(cards[0].JSON, &first) != nil || json.Unmarshal(cards[3].JSON, &record) != nil {
		t.Fatal("cards are not JSON")
	}
	if tags, _ := first["tags"].([]any); len(tags) != 1 || first["phase"] != "Running" {
		t.Fatalf("live card = %v", first)
	}
	if record["itemId"] != "item-1" || record["priority"] != float64(2) || record["draft"] != true || cards[3].ItemID != "item-1" {
		t.Fatalf("record card = %v", record)
	}
	if _, ok := record["notMine"]; ok {
		t.Fatal("a record key the board did not declare was kept")
	}
	if cards[2].Name != "session-gone" || cards[2].Phase != "" {
		t.Fatalf("a gone vessel's card = %+v", cards[2])
	}
	if _, err := core.Cards(ctx, "board", moduleapi.Viewer{}, []moduleapi.CardRef{{}}, moduleapi.CardOptions{}); err == nil {
		t.Fatal("an empty ref rendered")
	}
}

func TestCoreSessionsCardAndAnnotation(t *testing.T) {
	h := newTestHandler(t, taggedVessel("session-a", "old"))
	core := h.CoreSessions()
	ctx := context.Background()
	if _, err := core.Card(ctx, moduleapi.Viewer{}, "session-nope"); !errors.Is(err, moduleapi.ErrVesselNotFound) {
		t.Fatalf("unknown card: %v", err)
	}
	value := `["new"]`
	raw, err := core.SetAnnotation(ctx, moduleapi.Viewer{}, "session-a", tagsAnnotation, &value)
	var card map[string]any
	if err != nil || json.Unmarshal(raw, &card) != nil {
		t.Fatalf("SetAnnotation = %s, %v", raw, err)
	}
	if tags, _ := card["tags"].([]any); len(tags) != 1 || tags[0] != "new" {
		t.Fatalf("card after the patch = %v", card)
	}
	if raw, err = core.SetAnnotation(ctx, moduleapi.Viewer{}, "session-a", tagsAnnotation, nil); err != nil {
		t.Fatal(err)
	}
	var cleared map[string]any
	if json.Unmarshal(raw, &cleared) != nil || cleared["tags"] != nil {
		t.Fatalf("card after the delete = %s", raw)
	}
	live, err := core.Live(ctx)
	if err != nil || len(live) != 1 || live[0].Tracked {
		t.Fatalf("live = %+v, %v", live, err)
	}
	if _, err := core.SetAnnotation(ctx, moduleapi.Viewer{}, "session-nope", tagsAnnotation, nil); !errors.Is(err, moduleapi.ErrVesselNotFound) {
		t.Fatalf("annotating an unknown vessel: %v", err)
	}
}

// Live marks a conversation, so the board's CLI view leaves it off.
func TestCoreSessionsLiveMarksConversations(t *testing.T) {
	chat := taggedVessel("session-chat")
	chat.Annotations = map[string]string{chatsession.ChatSpaceAnnotation: chatsession.DashboardChatSpace}
	h := newTestHandler(t, chat, taggedVessel("session-work"))
	live, err := h.CoreSessions().Live(context.Background())
	if err != nil || len(live) != 2 {
		t.Fatalf("live = %+v, %v", live, err)
	}
	for _, lv := range live {
		if lv.Conversation != (lv.Name == "session-chat") {
			t.Errorf("%s: Conversation = %v", lv.Name, lv.Conversation)
		}
	}
}

// Delete ends a session only for its owner and outside maintenance, and a vessel already gone is no error.
func TestCoreSessionsDelete(t *testing.T) {
	owned := taggedVessel("session-owned")
	owned.Spec.OwnerID = testUserID(testUserEmail)
	h := newTestHandler(t, owned)
	core := h.CoreSessions()
	ctx := context.Background()
	owner := moduleapi.Viewer{UserID: owned.Spec.OwnerID}
	for _, tc := range []struct {
		name    string
		viewer  moduleapi.Viewer
		vessel  string
		want    error
		stillUp bool
		paused  bool
	}{
		{"stranger", moduleapi.Viewer{UserID: testUserID("bob@example.com")}, "session-owned", moduleapi.ErrNotSessionOwner, true, false},
		{"no viewer", moduleapi.Viewer{}, "session-owned", moduleapi.ErrNotSessionOwner, true, false},
		{"owner in maintenance", owner, "session-owned", nil, true, true},
		{"owner", owner, "session-owned", nil, false, false},
		{"owner again", owner, "session-owned", nil, false, false},
		{"unknown", owner, "session-nope", nil, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h.maintenance = nil
			if tc.paused {
				h.maintenance = maintenance.Fixed(maintenance.State{On: true, Message: "Moving."}, oneAdmin("riley@example.com"))
			}
			err := core.Delete(ctx, tc.viewer, tc.vessel)
			if herr, _ := errors.AsType[*moduleapi.HTTPError](err); tc.paused != (herr != nil && herr.Code == "maintenance") ||
				!tc.paused && !errors.Is(err, tc.want) {
				t.Fatalf("Delete = %v, want %v (maintenance %v)", err, tc.want, tc.paused)
			}
			if _, err := core.Card(ctx, moduleapi.Viewer{}, "session-owned"); (err == nil) != tc.stillUp {
				t.Fatalf("after Delete the vessel's card: %v, want up=%v", err, tc.stillUp)
			}
		})
	}
}

package web

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/RapidataAI/poseidon-core/gateway/internal/chatstore"
	"github.com/RapidataAI/poseidon-core/gateway/internal/db/dbtest"
	"github.com/RapidataAI/poseidon-core/gateway/internal/productitems"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
)

// TestChatsListWorkRecordStaysWithTheOwningChatIntegration pins the read-path
// rule the sidebar's Active section rests on: the durable work record belongs to
// the chat that owns the vessel, and an extra session sharing that pod carries
// none. Overlaying it by vessel name alone handed every sibling the owner's
// card, which put a whole pod's worth of chats into Active the moment one PR was
// linked. Skipped unless POSEIDON_TEST_DATABASE_URL is set.
//
//	docker run -d -e POSTGRES_PASSWORD=test -e POSTGRES_DB=poseidon \
//	  -p 55432:5432 postgres:17
//	POSEIDON_TEST_DATABASE_URL='postgres://postgres:test@localhost:55432/poseidon?sslmode=disable' \
//	  go test ./gateway/internal/web/ -run ChatsListWorkRecord -v
func TestChatsListWorkRecordStaysWithTheOwningChatIntegration(t *testing.T) {
	ctx := context.Background()
	database := dbtest.OpenDB(t)

	const (
		owner  = "chatwork-owner@example.com"
		vessel = "session-chatwork-host"
		extra  = "cht_chatworkextra1"
	)

	chats := chatstore.New(database)
	items := productitems.New(database)
	h := newTestHandler(t, mkVessel(vessel, time.Now().Add(-time.Hour)))
	withChatStore(h, chats)
	h.items = items

	author, err := chats.EnsureUser(ctx, owner, "Chat Work Owner")
	if err != nil {
		t.Fatalf("EnsureUser: %v", err)
	}
	// The vessel-owning chat addresses the pod by its name; the extra one rides
	// the same pod under a cht_ key, which is what ResolveTarget separates.
	ownerChat, err := chats.EnsureChatBySourceKey(ctx, author, chatstore.SourceDashboard, vessel, "the feature")
	if err != nil {
		t.Fatalf("EnsureChatBySourceKey owner: %v", err)
	}
	extraChat, err := chats.EnsureChatOnVessel(ctx, author, chatstore.SourceDashboard, extra, vessel, "a side question")
	if err != nil {
		t.Fatalf("EnsureChatBySourceKey extra: %v", err)
	}

	if _, err := items.Track(ctx, productitems.TrackInput{
		VesselName: vessel, Owner: moduleapi.Person{ID: testUserID(owner), Email: owner, Name: "Chat Work Owner"},
	}); err != nil {
		t.Fatalf("MirrorVessel: %v", err)
	}
	if err := items.SetWorkState(ctx, vessel, "review"); err != nil {
		t.Fatalf("SetWorkState: %v", err)
	}

	rows := listedRows[chatResponse](t, h, authed(httptest.NewRequest(http.MethodGet, "/api/sidebar", nil), "chatwork-sub", owner))

	var sawOwner, sawExtra bool
	for _, c := range rows {
		switch c.ID {
		case ownerChat:
			sawOwner = true
			if c.WorkState != "review" {
				t.Errorf("owning chat workState = %q, want review", c.WorkState)
			}
		case extraChat:
			sawExtra = true
			if c.SessionKey != extra {
				t.Errorf("extra chat sessionKey = %q, want %q", c.SessionKey, extra)
			}
			if c.WorkState != "" {
				t.Errorf("extra chat workState = %q; a chat sharing a vessel has no card of its own", c.WorkState)
			}
			if len(c.PRs) != 0 {
				t.Errorf("extra chat carries %d PRs; they belong to the owning chat", len(c.PRs))
			}
		}
	}
	if !sawOwner || !sawExtra {
		t.Fatalf("list returned owner=%v extra=%v; both chats must be listed", sawOwner, sawExtra)
	}
}

// TestChatsListExternalChatCarriesThreadVesselWorkIntegration pins that a chat
// started from an external chat thread reads its thread vessel's card: without it the
// sidebar treats a merged feature as a card-less conversation that never closes.
func TestChatsListExternalChatCarriesThreadVesselWorkIntegration(t *testing.T) {
	ctx := context.Background()
	database := dbtest.OpenDB(t)

	const (
		owner  = "threadwork-owner@example.com"
		space  = "rooms/THREADWORK"
		thread = "rooms/THREADWORK/threads/T1"
	)
	const threadVessel = "session-threadwork"

	chats := chatstore.New(database)
	items := productitems.New(database)
	h := newTestHandler(t, mkVessel(threadVessel, time.Now().Add(-time.Hour)))
	withChatStore(h, chats)
	h.items = items

	author, err := chats.EnsureUser(ctx, owner, "Thread Work Owner")
	if err != nil {
		t.Fatalf("EnsureUser: %v", err)
	}
	chatID, err := chats.EnsureChatBySourceKey(ctx, author, "chat_app", space+"|"+thread, "a thread feature")
	if err != nil {
		t.Fatalf("EnsureChatBySourceKey: %v", err)
	}
	if _, err := chats.ClaimChatVessel(ctx, chatID, "", threadVessel); err != nil {
		t.Fatal(err)
	}
	if _, err := items.Track(ctx, productitems.TrackInput{
		VesselName: threadVessel, Owner: moduleapi.Person{ID: testUserID(owner), Email: owner, Name: "Thread Work Owner"},
	}); err != nil {
		t.Fatalf("MirrorVessel: %v", err)
	}
	if err := items.SetWorkState(ctx, threadVessel, "done"); err != nil {
		t.Fatalf("SetWorkState: %v", err)
	}

	rows := listedRows[chatResponse](t, h, authed(httptest.NewRequest(http.MethodGet, "/api/sidebar", nil), "threadwork-sub", owner))
	for _, c := range rows {
		if c.ID != chatID {
			continue
		}
		if c.WorkState != "done" {
			t.Fatalf("external chat workState = %q, want done (its thread vessel's card)", c.WorkState)
		}
		return
	}
	t.Fatalf("external chat %s not listed", chatID)
}

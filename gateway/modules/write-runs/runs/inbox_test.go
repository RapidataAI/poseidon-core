package runs

import (
	"testing"
	"time"

	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
)

func TestInboxItems(t *testing.T) {
	t0 := time.Date(2026, 10, 5, 9, 0, 0, 0, time.UTC)
	req := moduleapi.InboxRequest{Owner: "me@example.com", Vessels: []moduleapi.InboxVessel{
		{Name: "session-a", Title: "Replay the payment DLQ"}, {Name: "session-untitled"}}}
	byVessel := map[string][]*Run{
		"session-a": {
			{ID: 7, SessionKey: "chat-x", VesselName: "session-a", AuthorID: "me@example.com", AuthorEmail: "Me@Example.com", Slug: "replay-dlq", Intent: "replay 40 messages", CreatedAt: t0},
			{VesselName: "session-a", AuthorID: "you@example.com", AuthorEmail: "you@example.com", Slug: "theirs", CreatedAt: t0.Add(2 * time.Hour)},
		},
		"session-untitled": {
			{VesselName: "session-untitled", AuthorID: "me@example.com", AuthorEmail: "me@example.com", Slug: "repair-orders", Intent: "fix 3 orders", CreatedAt: t0.Add(time.Hour)},
		},
	}

	items := inboxItems(req, byVessel)
	if len(items) != 2 {
		t.Fatalf("want the owner's 2 runs, got %d: %+v", len(items), items)
	}
	if items[0].Title != "repair-orders" || items[1].Title != "Replay the payment DLQ" {
		t.Fatalf("want newest first, titled by session then slug; got %q, %q", items[0].Title, items[1].Title)
	}
	if it := items[1]; it.Kind != "write_run" || it.Vessel != "session-a" || it.RunID != 7 || it.SessionKey != "chat-x" || it.Reason != "replay 40 messages" {
		t.Fatalf("unexpected item: %+v", it)
	}
	if got := inboxItems(moduleapi.InboxRequest{Owner: "nobody@x"}, byVessel); got != nil {
		t.Fatalf("no runs of the owner's must serialize as null, got %#v", got)
	}
}

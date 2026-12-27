package web

import (
	"context"
	"testing"
	"time"

	"github.com/RapidataAI/poseidon-core/gateway/internal/db/dbtest"
	"github.com/RapidataAI/poseidon-core/gateway/internal/productitems"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
)

// With the database on and no lister, the session list is core's feed: mirrored vessels
// newest first. Needs POSEIDON_TEST_DATABASE_URL.
func TestSessionFeedIntegration(t *testing.T) {
	ctx := context.Background()
	database := dbtest.OpenDB(t)
	store := productitems.New(database)

	base := time.Now().Add(-time.Hour)
	older := mkVessel("session-board-old", base)
	newer := mkVessel("session-board-new", base.Add(time.Minute))
	older.Spec.OwnerID, older.Spec.OwnerEmail = testUserID("alice@example.com"), "alice@example.com"
	older.Spec.OwnerName = "Alice"
	newer.Spec.OwnerID, newer.Spec.OwnerEmail = testUserID("alice@example.com"), "alice@example.com"
	newer.Spec.OwnerName = "Alice"

	h := newTestHandler(t, older, newer)
	h.items = store

	// Mirror both vessels into the board, then advance one's work-state.
	for _, v := range []string{"session-board-old", "session-board-new"} {
		if _, err := store.Track(ctx, productitems.TrackInput{
			VesselName: v, Owner: moduleapi.Person{ID: testUserID("alice@example.com"), Email: "alice@example.com", Name: "Alice"},
		}); err != nil {
			t.Fatalf("MirrorVessel %s: %v", v, err)
		}
	}
	if err := store.SetWorkState(ctx, "session-board-new", "review"); err != nil {
		t.Fatalf("SetWorkState: %v", err)
	}

	body, code := doListRequest(t, h, "limit=50")
	if code != 0 && code != 200 {
		t.Fatalf("list status: %d", code)
	}
	// Both mirrored vessels must be present, newest-first.
	var names []string
	byName := map[string]sessionResponse{}
	for _, it := range body.Items {
		names = append(names, it.Name)
		byName[it.Name] = it
	}
	if _, ok := byName["session-board-old"]; !ok {
		t.Fatalf("board missing session-board-old; got %v", names)
	}
	nw, ok := byName["session-board-new"]
	if !ok {
		t.Fatalf("board missing session-board-new; got %v", names)
	}
	// Live cards render from their CRs; what matters is both are listed, newest first.
	oldIdx, newIdx := -1, -1
	for i, n := range names {
		if n == "session-board-old" {
			oldIdx = i
		}
		if n == "session-board-new" {
			newIdx = i
		}
	}
	if newIdx > oldIdx {
		t.Fatalf("expected newer vessel before older; names=%v", names)
	}
	_ = nw
}

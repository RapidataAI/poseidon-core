package threads

import (
	"context"
	"errors"
	"testing"

	"github.com/RapidataAI/poseidon-core/pkg/moduleapi/moduletest"
	"github.com/RapidataAI/poseidon-core/pkg/threadsapi"
)

// A thread keeps its anchor and replies, leaves the open list once resolved, and resolves once.
// Needs POSEIDON_TEST_DATABASE_URL.
func TestStoreRoundTripIntegration(t *testing.T) {
	ctx := context.Background()
	s := NewStore(moduletest.Database(t, New()))
	const subject = "canvas:store-it"
	th, err := s.Create(ctx, threadsapi.NewThread{Subject: subject, Anchor: []byte(`{"key":"Decisions"}`),
		Quote: "one owner", Body: "why?", AuthorEmail: "Me@Example.com", VesselName: "session-a"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Reply(ctx, th.ID, threadsapi.AuthorPoseidon, "", "", "Because."); err != nil {
		t.Fatal(err)
	}
	got, err := s.Get(ctx, th.ID)
	if err != nil || got.AuthorEmail != "me@example.com" || string(got.Anchor) != `{"key": "Decisions"}` ||
		len(got.Replies) != 1 || threadsapi.AwaitsAgent(got) {
		t.Fatalf("get = %+v, %v", got, err)
	}
	if err := s.Resolve(ctx, th.ID, threadsapi.AuthorPoseidon); err != nil {
		t.Fatal(err)
	}
	if err := s.Resolve(ctx, th.ID, "me@example.com"); !errors.Is(err, threadsapi.ErrNotFound) {
		t.Fatalf("resolving twice = %v, want ErrNotFound", err)
	}
	open, _ := s.List(ctx, subject, false)
	all, _ := s.List(ctx, subject, true)
	if len(open) != 0 || len(all) != 1 || all[0].ResolvedBy != threadsapi.AuthorPoseidon || len(all[0].Replies) != 1 {
		t.Fatalf("open = %+v, all = %+v", open, all)
	}
	if _, err := s.Get(ctx, "not-a-uuid"); !errors.Is(err, threadsapi.ErrNotFound) {
		t.Fatalf("malformed id = %v, want ErrNotFound", err)
	}
}

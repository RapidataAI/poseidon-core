package threads

import (
	"context"
	"errors"
	"testing"

	"github.com/RapidataAI/poseidon-core/pkg/moduleapi/moduletest"
	"github.com/RapidataAI/poseidon-core/pkg/threadsapi"
)

// A thread keeps its anchor, replies and the pictures on each, leaves the open list once resolved, and resolves once.
// Needs POSEIDON_TEST_DATABASE_URL.
func TestStoreRoundTripIntegration(t *testing.T) {
	ctx := context.Background()
	s := NewStore(moduletest.Database(t, New()))
	const subject = "canvas:store-it"
	th, err := s.Create(ctx, threadsapi.NewThread{Subject: subject, Anchor: []byte(`{"key":"Decisions"}`),
		Quote: "one owner", Body: "why?", AuthorEmail: "Me@Example.com", VesselName: "session-a",
		Images: []threadsapi.NewImage{{Filename: "a.png", Mime: "image/png", Data: []byte("A")}}})
	if err != nil {
		t.Fatal(err)
	}
	r, added, err := s.ReplyWithImages(ctx, th.ID, threadsapi.AuthorPoseidon, "", "", "Because.",
		[]threadsapi.NewImage{{Filename: "b.png", Mime: "image/png", Data: []byte("B")}})
	if err != nil {
		t.Fatal(err)
	}
	got, err := s.Get(ctx, th.ID)
	if err != nil || got.AuthorEmail != "me@example.com" || string(got.Anchor) != `{"key": "Decisions"}` ||
		len(got.Replies) != 1 || threadsapi.AwaitsAgent(got) || len(got.Images) != 2 || got.Images[0].ReplyID != "" ||
		got.Images[1] != added[0] || added[0].ReplyID != r.ID {
		t.Fatalf("get = %+v, %v", got, err)
	}
	for _, c := range []struct {
		thread, image, want string
	}{
		{th.ID, got.Images[0].ID, "A"},
		{th.ID, added[0].ID, "B"},
		{"00000000-0000-4000-8000-000000000000", added[0].ID, ""},
	} {
		_, data, err := s.Image(ctx, c.thread, c.image)
		if string(data) != c.want || (c.want == "") != errors.Is(err, threadsapi.ErrNotFound) {
			t.Fatalf("Image(%s, %s) = %q, %v; want %q", c.thread, c.image, data, err, c.want)
		}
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

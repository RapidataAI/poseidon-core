package spawn

import (
	"context"
	"errors"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"
	"github.com/RapidataAI/poseidon-core/gateway/internal/chatstore"
	"github.com/RapidataAI/poseidon-core/gateway/internal/productitems"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
)

type fakeStarter struct {
	got    []moduleapi.Person
	opened []string
	err    error
	nil    bool
}

func (f *fakeStarter) OpenChat(_ context.Context, vesselName, id, pane, _ string) error {
	f.opened = append(f.opened, vesselName+"/"+id+"/"+pane)
	return nil
}

func (f *fakeStarter) SpawnCliVessel(_ context.Context, owner moduleapi.Person) (*poseidonv1alpha1.Vessel, error) {
	f.got = append(f.got, owner)
	if f.err != nil || f.nil {
		return nil, f.err
	}
	return &poseidonv1alpha1.Vessel{ObjectMeta: metav1.ObjectMeta{Name: "session-started"}}, nil
}

// Start is the router's interactive session spawn for the owner's users.id; a missing id, router or
// vessel is an error rather than an unnamed session.
func TestConversationsStartTheRoutersSession(t *testing.T) {
	ctx := context.Background()
	starter := &fakeStarter{}
	a := moduleapi.Person{ID: "u-a", Email: "a@example.com", Name: "A"}
	got, err := Conversations{Sessions: starter}.Start(ctx, a)
	if err != nil || got != "session-started" || len(starter.got) != 1 || starter.got[0] != a {
		t.Fatalf("Start = %q, %v; router got %+v", got, err, starter.got)
	}
	boom := errors.New("no keys")
	for name, tc := range map[string]struct {
		c   Conversations
		who moduleapi.Person
	}{
		"no router":      {Conversations{}, a},
		"router fails":   {Conversations{Sessions: &fakeStarter{err: boom}}, a},
		"router no name": {Conversations{Sessions: &fakeStarter{nil: true}}, a},
		"an email alone": {Conversations{Sessions: &fakeStarter{}}, moduleapi.Person{Email: "a@example.com"}},
	} {
		if v, err := tc.c.Start(ctx, tc.who); err == nil || v != "" {
			t.Errorf("%s: Start = %q, %v; want an error", name, v, err)
		}
	}
}

// Open keys the dashboard chat on the session key, else the vessel, without renaming its
// owner, and opens a keyed chat on its vessel; Detach drops the vessel's live feature once. Skipped without a test database.
func TestConversationsOpenAndDetach(t *testing.T) {
	ctx := context.Background()
	d := openDB(t)
	chats, items := chatstore.New(d), productitems.New(d)
	starter := &fakeStarter{}
	c := Conversations{Sessions: starter, Chats: chats, Items: items}
	ownerID, err := chats.EnsureUser(ctx, "conv-owner@example.com", "Conv Owner")
	if err != nil {
		t.Fatal(err)
	}
	owner := moduleapi.Person{ID: ownerID, Email: "conv-owner@example.com", Name: "Someone Else"}

	own, err := c.Open(ctx, moduleapi.ChatRef{Vessel: "session-conv-own"}, owner, "Rate limits")
	if err != nil {
		t.Fatal(err)
	}
	if again, err := c.Open(ctx, moduleapi.ChatRef{Vessel: "session-conv-own"}, owner, "Other"); err != nil || again != own {
		t.Fatalf("Open again = %q, %v; want %q", again, err, own)
	}
	if id, _ := chats.ChatIDBySourceKey(ctx, chatstore.SourceDashboard, "session-conv-own"); id != own {
		t.Fatalf("the vessel's own chat is %q, want %q", id, own)
	}
	keyed, err := c.Open(ctx, moduleapi.ChatRef{Vessel: "session-conv-own", SessionKey: "chat-conv-key"}, owner, "")
	if err != nil || keyed == own {
		t.Fatalf("Open by session key = %q, %v", keyed, err)
	}
	if id, _ := chats.ChatIDBySourceKey(ctx, chatstore.SourceDashboard, "chat-conv-key"); id != keyed {
		t.Fatalf("the keyed chat is %q, want %q", id, keyed)
	}
	if want := "session-conv-own/" + keyed + "/chat-conv-key"; len(starter.opened) != 1 || starter.opened[0] != want {
		t.Fatalf("opened on the vessel %v, want only %s", starter.opened, want)
	}
	if u, _, _ := (chatstore.Users{Store: chats}).Lookup(ctx, owner.Email); u.Name != "Conv Owner" {
		t.Errorf("Open renamed the owner to %q", u.Name)
	}
	if _, err := c.Open(ctx, moduleapi.ChatRef{}, owner, ""); err == nil {
		t.Error("Open without a vessel or key must fail")
	}

	if _, err := items.Track(ctx, productitems.TrackInput{VesselName: "session-conv-featured",
		Owner: owner, Title: "t", WorkState: "building"}); err != nil {
		t.Fatal(err)
	}
	if dropped, err := c.Detach(ctx, "session-conv-featured"); err != nil || !dropped {
		t.Fatalf("Detach = %v, %v; want the feature dropped", dropped, err)
	}
	if dropped, err := c.Detach(ctx, "session-conv-featured"); err != nil || dropped {
		t.Fatalf("Detach again = %v, %v; want nothing left to drop", dropped, err)
	}
}

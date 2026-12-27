package access

import (
	"context"
	"testing"

	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"

	"github.com/RapidataAI/poseidon-core/gateway/internal/chatstore"
	"github.com/RapidataAI/poseidon-core/gateway/internal/db/dbtest"
	"github.com/RapidataAI/poseidon-core/pkg/k8stest"
)

type stubPolicy bool

func (s stubPolicy) Can(context.Context, string, moduleapi.Permission) bool { return bool(s) }

func TestRolePrecedence(t *testing.T) {
	for _, tc := range []struct {
		name     string
		role     string
		opensAny stubPolicy
		want     Grant
	}{
		{"opening any chat outranks collaborator", chatstore.ShareCollaborator, true, Admin},
		{"collaborator stays collaborator", chatstore.ShareCollaborator, false, Collaborator},
		{"opening any chat outranks viewer", chatstore.ShareViewer, true, Admin},
		{"viewer stays viewer", chatstore.ShareViewer, false, Viewer},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := &Checker{Policy: tc.opensAny}
			if got := c.role(context.Background(), tc.role, "u-1", "chat", "cht_1"); got != tc.want {
				t.Fatalf("role() = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestGrantOpens(t *testing.T) {
	for _, tc := range []struct {
		name     string
		grant    Grant
		exposure string
		want     bool
	}{
		{"viewer opens an exposed page", Viewer, "app", true},
		{"viewer is kept off the terminal", Viewer, "", false},
		{"viewer is kept off the editor", Viewer, "code", false},
		{"collaborator opens the terminal", Collaborator, "", true},
		{"collaborator opens the editor", Collaborator, "code", true},
		{"no grant opens no page", Denied, "app", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.grant.Opens(tc.exposure); got != tc.want {
				t.Fatalf("%v.Opens(%q) = %v, want %v", tc.grant, tc.exposure, got, tc.want)
			}
		})
	}
}

func TestUnlistedParentWalk(t *testing.T) {
	ctx := context.Background()
	store := chatstore.New(dbtest.OpenDB(t))
	checker := &Checker{Chats: store, K8s: k8stest.NewClient(), Namespace: "poseidon"}

	adaID, err := store.EnsureUser(ctx, "ada@example.com", "Ada")
	if err != nil {
		t.Fatal(err)
	}
	boID, err := store.EnsureUser(ctx, "bo@example.com", "Bo")
	if err != nil {
		t.Fatal(err)
	}
	guestID, err := store.EnsureUser(ctx, "guest@example.com", "Guest")
	if err != nil {
		t.Fatal(err)
	}

	rootID, err := store.EnsureChatOnVessel(ctx, adaID, chatstore.SourceDashboard, "v-root", "v-root", "Root")
	if err != nil {
		t.Fatal(err)
	}
	midID, err := store.CreateForkChat(ctx, adaID, chatstore.SourceDashboard, "v-root:mid", "v-root", "Mid", rootID, true)
	if err != nil {
		t.Fatal(err)
	}
	leafID, err := store.CreateForkChat(ctx, adaID, chatstore.SourceDashboard, "v-root:leaf", "v-root", "Leaf", midID, true)
	if err != nil {
		t.Fatal(err)
	}
	// Viewer on immediate parent, collaborator further up on root.
	if ok, err := store.ShareChatWith(ctx, midID, adaID, guestID, chatstore.ShareViewer); err != nil || !ok {
		t.Fatalf("ShareChatWith(mid) = %v, %v", ok, err)
	}
	leafRec, ok, err := store.ChatByRouteID(ctx, leafID)
	if err != nil || !ok {
		t.Fatalf("ChatByRouteID(leaf) = %v, %v", ok, err)
	}
	if g, err := checker.Chat(ctx, guestID, leafRec); err != nil || g != Viewer {
		t.Fatalf("same-author parent viewer share = (%v, %v), want Viewer", g, err)
	}
	if ok, err := store.ShareChatWith(ctx, rootID, adaID, guestID, chatstore.ShareCollaborator); err != nil || !ok {
		t.Fatalf("ShareChatWith(root) = %v, %v", ok, err)
	}
	checker2 := &Checker{Chats: store, K8s: k8stest.NewClient(), Namespace: "poseidon"}
	if g, err := checker2.Chat(ctx, guestID, leafRec); err != nil || g != Collaborator {
		t.Fatalf("ancestor collaborator share = (%v, %v), want Collaborator", g, err)
	}

	// Unlisted child with a different author than the shared parent must be denied.
	otherChildID, err := store.CreateForkChat(ctx, boID, chatstore.SourceDashboard, "v-root:bo", "v-root", "BoFork", rootID, true)
	if err != nil {
		t.Fatal(err)
	}
	otherRec, ok, err := store.ChatByRouteID(ctx, otherChildID)
	if err != nil || !ok {
		t.Fatalf("ChatByRouteID(other) = %v, %v", ok, err)
	}
	if g, err := checker2.Chat(ctx, guestID, otherRec); err != nil || g != Denied {
		t.Fatalf("different-author parent walk = (%v, %v), want Denied", g, err)
	}
}

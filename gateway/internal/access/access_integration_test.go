package access

import (
	"context"
	"slices"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"
	"github.com/RapidataAI/poseidon-core/gateway/internal/authz"
	"github.com/RapidataAI/poseidon-core/gateway/internal/chatstore"
	"github.com/RapidataAI/poseidon-core/gateway/internal/db/dbtest"
	"github.com/RapidataAI/poseidon-core/pkg/k8stest"
)

func TestGrantsIntegration(t *testing.T) {
	ctx := context.Background()
	database := dbtest.OpenDB(t)
	chats := chatstore.New(database)

	const owner, friend, poster, stranger, admin = "acl-owner@example.com", "acl-friend@example.com",
		"acl-poster@example.com", "acl-stranger@example.com", "acl-admin@example.com"
	const viewer, outsider, dashPoster = "acl-viewer@example.com", "acl-outsider@example.org", "acl-dash-poster@example.com"
	ids := map[string]string{}
	for _, e := range []string{owner, friend, poster, stranger, admin, viewer, outsider, dashPoster} {
		id, err := chats.EnsureUser(ctx, e, e)
		if err != nil {
			t.Fatal(err)
		}
		ids[e] = id
	}
	policy := &authz.PolicyHolder{}
	policy.Store(authz.Compile(nil, []string{admin}, nil, nil))

	const vessel = "session-acl-test"
	chatID, err := chats.EnsureChatOnVessel(ctx, ids[owner], "channel", "acl-thread", vessel, "acl")
	if err != nil {
		t.Fatal(err)
	}
	dashChat, err := chats.EnsureChatOnVessel(ctx, ids[owner], chatstore.SourceDashboard, vessel, vessel, "acl dashboard")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := chats.AppendText(ctx, dashChat, chatstore.RoleUser, ids[dashPoster], "posted on the dashboard"); err != nil {
		t.Fatal(err)
	}
	if ok, err := chats.ShareChatWith(ctx, chatID, ids[owner], ids[friend], chatstore.ShareCollaborator); err != nil || !ok {
		t.Fatalf("share: %v %v", ok, err)
	}
	if ok, err := chats.ShareChatWith(ctx, chatID, ids[owner], ids[viewer], chatstore.ShareViewer); err != nil || !ok {
		t.Fatalf("share as viewer: %v %v", ok, err)
	}
	if ok, err := chats.AddChatToOwnList(ctx, chatID, chatstore.VisibilityPrivate, ids[friend]); err != nil || !ok {
		t.Fatalf("add to own list: %v %v", ok, err)
	}
	if _, err := chats.AppendText(ctx, chatID, chatstore.RoleUser, ids[poster], "posted from the thread"); err != nil {
		t.Fatal(err)
	}

	k8s := k8stest.NewBuilder().WithObjects(&poseidonv1alpha1.Vessel{
		ObjectMeta: metav1.ObjectMeta{Name: vessel, Namespace: "poseidon"},
		// The CR names the stranger's email: only ownerID makes an owner.
		Spec: poseidonv1alpha1.VesselSpec{OwnerID: ids[owner], OwnerEmail: stranger},
	}).Build()
	c := &Checker{Chats: chats, K8s: k8s, Namespace: "poseidon", Policy: authz.Service{Subjects: chats, Bindings: policy}}

	rec, found, err := chats.ChatByRouteID(ctx, chatID)
	if err != nil || !found {
		t.Fatalf("chat: %v %v", found, err)
	}
	check := func(grants map[string]Grant) {
		t.Helper()
		c.cache = nil
		for who, want := range grants {
			if g, found, err := c.Vessel(ctx, ids[who], vessel); err != nil || !found || g != want {
				t.Errorf("Vessel(%s) = %v %v %v, want %v", who, g, found, err, want)
			}
			if g, err := c.Chat(ctx, ids[who], rec); err != nil || g != want {
				t.Errorf("Chat(%s) = %v %v, want %v", who, g, err, want)
			}
		}
	}
	check(map[string]Grant{owner: Owner, friend: Collaborator, poster: Collaborator, stranger: Denied, admin: Admin,
		viewer: Viewer, outsider: Denied, dashPoster: Denied})
	people, err := c.People(ctx, vessel, ids[owner])
	if err != nil {
		t.Fatal(err)
	}
	slices.Sort(people)
	want := []string{ids[friend], ids[owner], ids[poster]}
	slices.Sort(want)
	if !slices.Equal(people, want) {
		t.Errorf("People = %v, want %v: SSH admits no stranger, viewer, dashboard poster or admin by role", people, want)
	}
	if err := chats.SetChatVisibility(ctx, chatID, chatstore.VisibilityOrg); err != nil {
		t.Fatal(err)
	}
	if rec, _, err = chats.ChatByRouteID(ctx, chatID); err != nil {
		t.Fatal(err)
	}
	check(map[string]Grant{stranger: Viewer, outsider: Denied, friend: Collaborator, admin: Admin})
	if ok, err := chats.AddChatToOwnList(ctx, chatID, chatstore.VisibilityOrg, ids[stranger]); err != nil || !ok {
		t.Fatalf("stranger adds the org chat to their list: %v %v", ok, err)
	}
	forkID, err := chats.EnsureChatBySourceKey(ctx, ids[owner], chatstore.SourceDashboard, "session-acl-fork", "fork")
	if err != nil {
		t.Fatal(err)
	}
	if err := chats.SetChatParent(ctx, forkID, chatID); err != nil {
		t.Fatal(err)
	}
	if err := chats.SetChatUnlisted(ctx, forkID, true); err != nil {
		t.Fatal(err)
	}
	if ok, err := chats.AddChatToOwnList(ctx, forkID, chatstore.VisibilityPrivate, ids[stranger]); err != nil || !ok {
		t.Fatalf("stranger adds the unlisted fork to their list: %v %v", ok, err)
	}
	if err := chats.SetChatVisibility(ctx, chatID, chatstore.VisibilityPrivate); err != nil {
		t.Fatal(err)
	}
	if rec, _, err = chats.ChatByRouteID(ctx, chatID); err != nil {
		t.Fatal(err)
	}
	check(map[string]Grant{stranger: Denied, viewer: Viewer, friend: Collaborator})
	setSelfShare := func(role any) {
		if _, err := database.Pool.Exec(ctx, `UPDATE chat_members SET share_role = $3::text,
			shared_by = CASE WHEN $3::text IS NULL THEN NULL ELSE user_id END,
			shared_at = CASE WHEN $3::text IS NULL THEN NULL ELSE now() END
			WHERE chat_id::text = $1 AND user_id = $2`, chatID, ids[stranger], role); err != nil {
			t.Fatal(err)
		}
	}
	setSelfShare("viewer")
	check(map[string]Grant{stranger: Denied})
	setSelfShare(nil)
	fork, _, err := chats.ChatByRouteID(ctx, forkID)
	if err != nil {
		t.Fatal(err)
	}
	for who, want := range map[string]Grant{stranger: Denied, viewer: Viewer} {
		if g, err := c.Chat(ctx, ids[who], fork); err != nil || g != want {
			t.Errorf("private parent's unlisted fork: Chat(%s) = %v %v, want %v", who, g, err, want)
		}
	}
	for _, vis := range []string{chatstore.VisibilityOrg, chatstore.VisibilityPrivate} {
		if vis == chatstore.VisibilityPrivate {
			if ok, err := chats.AddChatToOwnList(ctx, chatID, chatstore.VisibilityOrg, ids[stranger]); err != nil || !ok {
				t.Fatalf("stranger re-adds the org chat: %v %v", ok, err)
			}
			if ok, err := chats.ShareChatWith(ctx, chatID, ids[owner], ids[stranger], "viewer"); err != nil || !ok {
				t.Fatalf("owner shares with the self-added stranger: %v %v", ok, err)
			}
		}
		if err := chats.SetChatVisibility(ctx, chatID, vis); err != nil {
			t.Fatal(err)
		}
	}
	if rec, _, err = chats.ChatByRouteID(ctx, chatID); err != nil {
		t.Fatal(err)
	}
	check(map[string]Grant{stranger: Viewer})
	if _, found, err := c.Vessel(ctx, ids[stranger], "session-acl-missing"); err != nil || found {
		t.Errorf("an unknown vessel must report not found: %v %v", found, err)
	}
	const gone = "session-acl-gone"
	if _, err := database.Pool.Exec(ctx, "INSERT INTO vessels (name, owner_id, gone_at) VALUES ($1, $2, now())", gone, ids[owner]); err != nil {
		t.Fatal(err)
	}
	for who, want := range map[string]Grant{owner: Owner, stranger: Denied} {
		if g, found, err := c.Vessel(ctx, ids[who], gone); err != nil || !found || g != want {
			t.Errorf("gone Vessel(%s) = %v %v %v, want %v from its row", who, g, found, err, want)
		}
	}
}

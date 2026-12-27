package chatstore

import (
	"context"
	"fmt"
	"testing"

	"github.com/RapidataAI/poseidon-core/gateway/internal/db/dbtest"
	"github.com/RapidataAI/poseidon-core/pkg/sharedpolicy"
)

// A relayed sender other than the owner marks the vessel shared, unless their turn is a review comment.
func TestVesselHasRelayedTurnsIntegration(t *testing.T) {
	ctx := context.Background()
	database := dbtest.OpenDB(t)
	s := New(database)
	owner, err := s.EnsureUser(ctx, "relayed-owner@example.com", "Owner")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name string
		in   AppendInput
		want bool
	}{
		{"the owner's own review comment", AppendInput{Origin: "review", Sender: "Owner", SenderID: owner}, false},
		{"a teammate's review comment", AppendInput{Origin: "review", Sender: "Ada", SenderID: "u-ada", SenderEmail: "ada@x"}, false},
		{"a code host reviewer", AppendInput{Origin: "review", Sender: "octocat"}, false},
		{"a teammate answering as a stakeholder", AppendInput{Origin: OriginExternal, Sender: "Ada", SenderEmail: "ada@x"}, true},
		{"a parent vessel", AppendInput{Origin: OriginParent, Sender: "ves-parent"}, false},
		{"a shared parent relay", AppendInput{Origin: OriginParent, Sender: "ves-shared-parent", SharedRelay: true}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			vessel := "ves-relayed-" + tc.in.Origin + "-" + tc.in.Sender
			if _, err := s.EnsureChatBySourceKey(ctx, owner, SourceDashboard, vessel, "x"); err != nil {
				t.Fatal(err)
			}
			tc.in.Role, tc.in.Text = RoleUser, "hi"
			if _, err := s.AppendBySourceKey(ctx, SourceDashboard, vessel, tc.in); err != nil {
				t.Fatal(err)
			}
			if got, err := s.VesselHasRelayedTurns(ctx, vessel, owner); err != nil || got != tc.want {
				t.Fatalf("relayed = %v, %v; want %v", got, err, tc.want)
			}
			// A sibling vessel without relayed turns must never match another vessel's sharedRelay turn.
			other := vessel + "-clean"
			if _, err := s.EnsureChatBySourceKey(ctx, owner, SourceDashboard, other, "x"); err != nil {
				t.Fatal(err)
			}
			if got, err := s.VesselHasRelayedTurns(ctx, other, owner); err != nil || got {
				t.Fatalf("clean sibling relayed = %v, %v; want false", got, err)
			}
		})
	}
}

func TestVesselSharedPolicyStateIntegration(t *testing.T) {
	ctx := context.Background()
	database := dbtest.OpenDB(t)
	s := New(database)
	owner, err := s.EnsureUser(ctx, "sp-owner@example.com", "Owner")
	if err != nil {
		t.Fatal(err)
	}
	collab, err := s.EnsureUser(ctx, "sp-collab@example.com", "Collab")
	if err != nil {
		t.Fatal(err)
	}
	// Missing vessels and user_profiles rows must resolve cleanly without ErrNoRows.
	st, err := s.VesselSharedPolicyState(ctx, "ves-no-row", owner)
	if err != nil || st.Shared || st.VesselOwnerMismatch {
		t.Fatalf("missing rows state = %+v, err = %v", st, err)
	}
	// Collaborator share sets shared_ever atomically; unsharing keeps shared_ever sticky.
	cid, err := s.EnsureChatBySourceKey(ctx, owner, SourceDashboard, "ves-sticky", "t")
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := s.ShareChatWith(ctx, cid, owner, collab, ShareCollaborator); err != nil || !ok {
		t.Fatalf("ShareChatWith: ok=%v err=%v", ok, err)
	}
	if ok, _, err := s.UnshareChatWith(ctx, cid, owner, collab); err != nil || !ok {
		t.Fatalf("UnshareChatWith: ok=%v err=%v", ok, err)
	}
	st, err = s.VesselSharedPolicyState(ctx, "ves-sticky", owner)
	if err != nil || !st.Shared {
		t.Fatalf("post-unshare state = %+v, err = %v (want Shared=true)", st, err)
	}
}

func TestChatReachesOnlyIntegration(t *testing.T) {
	ctx := context.Background()
	s := New(dbtest.OpenDB(t))
	user := func(name string) string {
		id, err := s.EnsureUser(ctx, "reaches-"+name+"@example.com", name)
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	owner, other := user("owner"), user("other")
	for i, tc := range []struct {
		name string
		// exec changes the owner's chat $1, or with sibling a second chat of theirs on the vessel.
		exec    string
		sibling bool
		reader  string
		want    bool
	}{
		{name: "private to its owner", reader: owner, want: true},
		{name: "asked for someone else", reader: other},
		{name: "asked without an owner"},
		{name: "visible to the org", exec: `UPDATE chats SET visibility = 'org' WHERE id = $1`, reader: owner},
		{name: "shared view-only", exec: `INSERT INTO chat_members (chat_id, user_id, share_role, shared_by, shared_at)
			SELECT id, '` + other + `', 'viewer', author_id, now() FROM chats WHERE id = $1`, reader: owner},
		{name: "a member without a grant", exec: `INSERT INTO chat_members (chat_id, user_id)
			SELECT id, '` + other + `' FROM chats WHERE id = $1`, reader: owner, want: true},
		{name: "someone else posted", exec: `INSERT INTO messages (chat_id, seq, role, content, author_id)
			SELECT id, 1, 'user', '{}', '` + other + `' FROM chats WHERE id = $1`, reader: owner},
		{name: "someone answered over a relay", exec: `INSERT INTO messages (chat_id, seq, role, content)
			SELECT id, 1, 'user', '{"origin":"stakeholder","senderEmail":"ada@x"}' FROM chats WHERE id = $1`, reader: owner},
		{name: "once shared for editing", exec: `INSERT INTO vessels (name, owner_id, shared_ever)
			SELECT vessel, author_id, true FROM chats WHERE id = $1`, reader: owner},
		{name: "unlisted under a parent visible to the org", exec: `WITH p AS (INSERT INTO chats (author_id, source, external_key, vessel, visibility)
			SELECT author_id, 'dashboard', 'ves-reaches-parent', 'ves-reaches-parent', 'org' FROM chats WHERE id = $1 RETURNING id)
			UPDATE chats SET unlisted = true, parent_chat_id = p.id FROM p WHERE chats.id = $1`, reader: owner},
		{name: "listed under a parent visible to the org", exec: `WITH p AS (INSERT INTO chats (author_id, source, external_key, vessel, visibility)
			SELECT author_id, 'dashboard', 'ves-reaches-other', 'ves-reaches-other', 'org' FROM chats WHERE id = $1 RETURNING id)
			UPDATE chats SET parent_chat_id = p.id FROM p WHERE chats.id = $1`, reader: owner, want: true},
		{name: "bookmarked by someone it is not shared with", exec: `INSERT INTO chat_members (chat_id, user_id, share_role, shared_by, shared_at)
			SELECT id, '` + other + `', 'viewer', '` + other + `', now() FROM chats WHERE id = $1`, reader: owner, want: true},
		{name: "a private sibling chat", sibling: true, reader: owner, want: true},
		{name: "a sibling chat visible to the org", sibling: true, exec: `UPDATE chats SET visibility = 'org' WHERE id = $1`, reader: owner},
		{name: "a sibling chat of someone else", sibling: true, exec: `UPDATE chats SET author_id = '` + other + `' WHERE id = $1`, reader: owner},
		{name: "moved to another vessel", exec: `UPDATE chats SET vessel = 'ves-elsewhere' WHERE id = $1`, reader: owner},
	} {
		t.Run(tc.name, func(t *testing.T) {
			vessel := fmt.Sprintf("ves-reaches-%d", i)
			chat := func(key string) (id string) {
				if err := s.db.Pool.QueryRow(ctx, `INSERT INTO chats (author_id, source, external_key, vessel)
					VALUES ($1, 'dashboard', $2, $3) RETURNING id`, owner, key, vessel).Scan(&id); err != nil {
					t.Fatal(err)
				}
				return id
			}
			asked := chat(vessel)
			target := asked
			if tc.sibling {
				target = chat(vessel + "-sibling")
			}
			if tc.exec != "" {
				if _, err := s.db.Pool.Exec(ctx, tc.exec, target); err != nil {
					t.Fatal(err)
				}
			}
			got, err := s.ChatReachesOnly(ctx, asked, vessel, tc.reader)
			if got != tc.want || (err != nil) != (tc.reader == "") {
				t.Fatalf("ChatReachesOnly = %v, %v; want %v", got, err, tc.want)
			}
		})
	}
}

func TestUserAndVesselSharedPolicyCRUD(t *testing.T) {
	ctx := context.Background()
	s := New(dbtest.OpenDB(t))
	owner, err := s.EnsureUser(ctx, "sp-crud-owner@example.com", "Owner")
	if err != nil {
		t.Fatal(err)
	}
	other, err := s.EnsureUser(ctx, "sp-crud-other@example.com", "Other")
	if err != nil {
		t.Fatal(err)
	}

	if got, err := s.UserSharedPolicy(ctx, owner); err != nil || got != nil {
		t.Fatalf("initial user policy = %v, %v", got, err)
	}
	if err := s.SetUserSharedPolicy(ctx, owner, map[string]bool{"message": true}); err != nil {
		t.Fatalf("SetUserSharedPolicy: %v", err)
	}
	if got, err := s.UserSharedPolicy(ctx, owner); err != nil || !got["message"] {
		t.Fatalf("user policy = %v, %v", got, err)
	}
	if err := s.SetUserSharedPolicy(ctx, owner, nil); err != nil {
		t.Fatalf("clear user policy: %v", err)
	}
	if got, err := s.UserSharedPolicy(ctx, owner); err != nil || got != nil {
		t.Fatalf("cleared user policy = %v, %v", got, err)
	}

	ok, err := s.SetVesselSharedPolicy(ctx, "ves-crud", owner, map[string]bool{"mcp:gdrive": true})
	if err != nil || !ok {
		t.Fatalf("SetVesselSharedPolicy: ok=%v err=%v", ok, err)
	}
	st, err := s.VesselSharedPolicyState(ctx, "ves-crud", owner)
	if err != nil {
		t.Fatalf("VesselSharedPolicyState: %v", err)
	}
	if got, err := sharedpolicy.DecodeStoredOverrides(st.VesselPolicy); err != nil || !got["mcp:gdrive"] {
		t.Fatalf("vessel policy = %v, %v", got, err)
	}
	// Another user cannot overwrite owner's vessel policy row.
	if ok, err := s.SetVesselSharedPolicy(ctx, "ves-crud", other, map[string]bool{"message": true}); err != nil || ok {
		t.Fatalf("foreign owner SetVesselSharedPolicy: ok=%v err=%v; want false, nil", ok, err)
	}
}

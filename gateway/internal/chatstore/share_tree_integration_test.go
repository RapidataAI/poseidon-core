package chatstore

import (
	"context"
	"slices"
	"testing"

	"github.com/RapidataAI/poseidon-core/gateway/internal/db/dbtest"
)

func TestShareTreeIntegration(t *testing.T) {
	ctx := context.Background()
	database := dbtest.OpenDB(t)
	s := New(database)

	const owner, friend, other = "tree-owner@example.com", "tree-friend@example.com", "tree-other@example.com"
	uid := map[string]string{}
	for _, e := range []string{owner, friend, other} {
		id, err := s.EnsureUser(ctx, e, e)
		if err != nil {
			t.Fatalf("EnsureUser %s: %v", e, err)
		}
		uid[e] = id
	}
	chat := func(author, key, parent string) string {
		id, err := s.EnsureChatOnVessel(ctx, uid[author], SourceDashboard, key, key, key)
		if err != nil {
			t.Fatalf("EnsureChatBySourceKey %s: %v", key, err)
		}
		if parent != "" {
			if err := s.SetChatParent(ctx, id, parent); err != nil {
				t.Fatalf("SetChatParent %s: %v", key, err)
			}
		}
		return id
	}
	root := chat(owner, "ves-tree-root", "")
	child := chat(owner, "ves-tree-child", root)
	grandchild := chat(owner, "ves-tree-grand", child)
	foreign := chat(other, "ves-tree-foreign", child)
	var late, moved string

	role := func(id string) string {
		r, err := s.UserChatRole(ctx, id, idOfEmail(t, s, friend))
		if err != nil {
			t.Fatalf("UserChatRole: %v", err)
		}
		return r
	}
	steps := []struct {
		name string
		act  func()
		want func() map[string]string
	}{
		{"share child reaches below, not the parent", func() {
			if ok, err := s.ShareChatWith(ctx, child, idOfEmail(t, s, owner), idOfEmail(t, s, friend), ShareViewer); err != nil || !ok {
				t.Fatalf("share child: ok=%v err=%v", ok, err)
			}
		}, func() map[string]string {
			return map[string]string{root: "", child: ShareViewer, grandchild: ShareViewer, foreign: ""}
		}},
		{"share root reaches the whole same-author tree", func() {
			if ok, err := s.ShareChatWith(ctx, root, idOfEmail(t, s, owner), idOfEmail(t, s, friend), ShareCollaborator); err != nil || !ok {
				t.Fatalf("share root: ok=%v err=%v", ok, err)
			}
		}, func() map[string]string {
			return map[string]string{root: ShareCollaborator, child: ShareCollaborator, grandchild: ShareCollaborator, foreign: ""}
		}},
		{"a child born later inherits the parent's shares", func() {
			late = chat(owner, "ves-tree-late", grandchild)
		}, func() map[string]string { return map[string]string{late: ShareCollaborator} }},
		{"a share without a role keeps an editor an editor", func() {
			if ok, err := s.ShareChatWith(ctx, root, idOfEmail(t, s, owner), idOfEmail(t, s, friend), ""); err != nil || !ok {
				t.Fatalf("re-share root: ok=%v err=%v", ok, err)
			}
		}, func() map[string]string {
			return map[string]string{root: ShareCollaborator, child: ShareCollaborator, late: ShareCollaborator}
		}},
		{"unshare root clears the tree", func() {
			if ok, removed, err := s.UnshareChatWith(ctx, root, idOfEmail(t, s, owner), idOfEmail(t, s, friend)); err != nil || !ok || !removed {
				t.Fatalf("unshare: ok=%v removed=%v err=%v", ok, removed, err)
			}
		}, func() map[string]string { return map[string]string{root: "", child: "", grandchild: "", late: ""} }},
		{"removing a shared root from my own list clears the tree", func() {
			if ok, err := s.ShareChatWith(ctx, root, uid[owner], uid[friend], ShareViewer); err != nil || !ok {
				t.Fatalf("share root: ok=%v err=%v", ok, err)
			}
			if found, isAuthor, err := s.RemoveChatFromOwnList(ctx, root, uid[friend]); err != nil || !found || isAuthor {
				t.Fatalf("remove from list: found=%v isAuthor=%v err=%v", found, isAuthor, err)
			}
		}, func() map[string]string { return map[string]string{root: "", child: "", grandchild: "", late: ""} }},
		{"a new share without a role is view-only", func() {
			if ok, err := s.ShareChatWith(ctx, child, idOfEmail(t, s, owner), idOfEmail(t, s, friend), ""); err != nil || !ok {
				t.Fatalf("share child: ok=%v err=%v", ok, err)
			}
		}, func() map[string]string {
			return map[string]string{root: "", child: ShareViewer, grandchild: ShareViewer}
		}},
		{"posting on a dashboard chat grants nothing once the share is gone", func() {
			if _, err := s.AppendText(ctx, child, RoleUser, idOfEmail(t, s, friend), "posted while shared"); err != nil {
				t.Fatal(err)
			}
			if ok, removed, err := s.UnshareChatWith(ctx, child, idOfEmail(t, s, owner), idOfEmail(t, s, friend)); err != nil || !ok || !removed {
				t.Fatalf("unshare child: ok=%v removed=%v err=%v", ok, removed, err)
			}
		}, func() map[string]string { return map[string]string{child: "", grandchild: ""} }},
		{"posting in a channel thread edits it", func() {
			thread, err := s.EnsureChatOnVessel(ctx, uid[owner], "channel", "tree-thread", "ves-tree-root", "thread")
			if err != nil {
				t.Fatal(err)
			}
			if _, err := s.AppendText(ctx, thread, RoleUser, idOfEmail(t, s, friend), "posted in the thread"); err != nil {
				t.Fatal(err)
			}
			late = thread
		}, func() map[string]string { return map[string]string{late: ShareCollaborator, child: ""} }},
		{"a channel poster with a viewer share edits it in the sidebar too", func() {
			if ok, err := s.ShareChatWith(ctx, late, uid[owner], uid[friend], ShareViewer); err != nil || !ok {
				t.Fatalf("share thread: ok=%v err=%v", ok, err)
			}
			feed, err := s.ChatsForUser(ctx, uid[friend], 100, 0)
			if err != nil {
				t.Fatal(err)
			}
			i := slices.IndexFunc(feed, func(c ChatSummary) bool { return c.ID == late })
			if i < 0 || feed[i].ViewOnly {
				t.Fatalf("thread missing from the poster's sidebar or view-only (index %d)", i)
			}
		}, func() map[string]string { return map[string]string{late: ShareCollaborator} }},
		{"a transfer leaves the previous author an editor by the new author's share", func() {
			moved = chat(friend, "ves-tree-moved", "")
			if ok, err := s.ReassignChatByVessel(ctx, "ves-tree-moved", uid[owner]); err != nil || !ok {
				t.Fatalf("reassign: ok=%v err=%v", ok, err)
			}
			recips, err := s.ListShareRecipients(ctx, moved)
			if err != nil || len(recips) != 1 || recips[0].ID != uid[friend] || recips[0].SharedBy.ID != uid[owner] {
				t.Fatalf("recipients after transfer = %+v err=%v, want friend shared by owner", recips, err)
			}
		}, func() map[string]string { return map[string]string{moved: ShareCollaborator} }},
	}
	for _, st := range steps {
		st.act()
		for id, want := range st.want() {
			if got := role(id); got != want {
				t.Errorf("%s: chat %s role=%q want %q", st.name, id, got, want)
			}
		}
	}

	vessels, err := s.DescendantVessels(ctx, "ves-tree-root")
	if err != nil {
		t.Fatalf("DescendantVessels: %v", err)
	}
	slices.Sort(vessels)
	if want := []string{"ves-tree-child", "ves-tree-grand", "ves-tree-late"}; !slices.Equal(vessels, want) {
		t.Fatalf("DescendantVessels = %v, want %v", vessels, want)
	}
}

func TestShareRecipientsIntegration(t *testing.T) {
	ctx := context.Background()
	database := dbtest.OpenDB(t)
	s := New(database)
	const author, friend, lister, poster, host = "recips-author@example.com", "recips-friend@example.com",
		"recips-lister@example.com", "recips-poster@example.com", "recips-host@example.com"
	uid := map[string]string{}
	for _, e := range []string{author, friend, lister, poster, host} {
		id, err := s.EnsureUser(ctx, e, e)
		if err != nil {
			t.Fatal(err)
		}
		uid[e] = id
	}
	if _, err := database.Pool.Exec(ctx, "INSERT INTO vessels (name, owner_id) VALUES ('ves-recips-hosted', $1)", uid[host]); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, source, vessel string
		want                 []string
	}{
		{"a dashboard chat lists its shares, not its posters", SourceDashboard, "ves-recips-dash",
			[]string{friend + " viewer share", host + " collaborator share"}},
		{"a channel thread lists every poster as posted, share or not", "channel", "ves-recips-thread",
			[]string{friend + " collaborator posted", host + " collaborator posted", poster + " collaborator posted"}},
		{"the vessel row's owner lists like anyone else", "channel", "ves-recips-hosted",
			[]string{friend + " collaborator posted", host + " collaborator posted", poster + " collaborator posted"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			chat, err := s.EnsureChatOnVessel(ctx, uid[author], tc.source, tc.vessel, tc.vessel, tc.name)
			if err != nil {
				t.Fatal(err)
			}
			if ok, err := s.ShareChatWith(ctx, chat, uid[author], uid[friend], ShareViewer); err != nil || !ok {
				t.Fatalf("share: %v %v", ok, err)
			}
			if err := s.SetChatVisibility(ctx, chat, VisibilityOrg); err != nil {
				t.Fatal(err)
			}
			if ok, err := s.AddChatToOwnList(ctx, chat, VisibilityOrg, uid[lister]); err != nil || !ok {
				t.Fatalf("add to own list: %v %v", ok, err)
			}
			for _, who := range []string{author, friend, poster, host} {
				if _, err := s.AppendText(ctx, chat, RoleUser, uid[who], "hello"); err != nil {
					t.Fatal(err)
				}
			}
			if ok, err := s.ShareChatWith(ctx, chat, uid[author], uid[host], ShareCollaborator); err != nil || !ok {
				t.Fatalf("share host: %v %v", ok, err)
			}
			recips, err := s.ListShareRecipients(ctx, chat)
			if err != nil {
				t.Fatal(err)
			}
			var got []string
			for _, r := range recips {
				got = append(got, r.Email+" "+r.Role+" "+r.Via)
			}
			if !slices.Equal(got, tc.want) {
				t.Fatalf("recipients = %v, want %v", got, tc.want)
			}
		})
	}
}

// Concurrent transfers each share back to the author they replaced, so nobody who held the chat loses it.
func TestConcurrentTransfersShareBackToEachPreviousAuthor(t *testing.T) {
	ctx := context.Background()
	s := New(dbtest.OpenDB(t))
	uid := map[string]string{}
	for _, e := range []string{"race-a@example.com", "race-b@example.com", "race-c@example.com"} {
		id, err := s.EnsureUser(ctx, e, e)
		if err != nil {
			t.Fatal(err)
		}
		uid[e] = id
	}
	chat, err := s.EnsureChatOnVessel(ctx, uid["race-a@example.com"], SourceDashboard, "ves-race", "ves-race", "ves-race")
	if err != nil {
		t.Fatal(err)
	}
	errs := make(chan error, 2)
	for _, to := range []string{"race-b@example.com", "race-c@example.com"} {
		go func() {
			_, err := s.ReassignChatByVessel(ctx, "ves-race", uid[to])
			errs <- err
		}()
	}
	for range 2 {
		if err := <-errs; err != nil {
			t.Fatal(err)
		}
	}
	rec, _, err := s.ChatByRouteID(ctx, chat)
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range uid {
		if id == rec.AuthorID {
			continue
		}
		if role, err := s.UserChatRole(ctx, chat, id); err != nil || role != ShareCollaborator {
			t.Errorf("user %s role = %q err=%v, want collaborator", id, role, err)
		}
	}
}

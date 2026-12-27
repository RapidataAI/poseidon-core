package chatstore

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/RapidataAI/poseidon-core/gateway/internal/db/dbtest"
	"github.com/RapidataAI/poseidon-core/pkg/blobstore"
	"github.com/RapidataAI/poseidon-core/pkg/ids"
)

// TestChatStoreRoundTripIntegration exercises core migrations and every chatstore method against
// a real Postgres. Skipped unless POSEIDON_TEST_DATABASE_URL is set:
//
//	docker run -d -e POSTGRES_PASSWORD=test -e POSTGRES_DB=poseidon \
//	  -p 55432:5432 postgres:17
//	POSEIDON_TEST_DATABASE_URL='postgres://postgres:test@localhost:55432/poseidon?sslmode=disable' \
//	  go test ./gateway/internal/chatstore/ -run Integration -v
func TestChatStoreRoundTripIntegration(t *testing.T) {
	ctx := context.Background()
	database := dbtest.OpenDB(t)

	s := New(database)

	// EnsureUser is idempotent on email and refreshes display_name.
	uid, err := s.EnsureUser(ctx, "alice@example.com", "Alice")
	if err != nil {
		t.Fatalf("EnsureUser: %v", err)
	}
	uid2, err := s.EnsureUser(ctx, "alice@example.com", "Alice Smith")
	if err != nil || uid2 != uid {
		t.Fatalf("EnsureUser idempotency: uid=%q uid2=%q err=%v", uid, uid2, err)
	}

	// EnsureChatBySourceKey is get-or-create on (source, external_key).
	key := "spaces/AAA|threads/BBB"
	cid, err := s.EnsureChatBySourceKey(ctx, uid, "chat_app", key, "first title")
	if err != nil {
		t.Fatalf("EnsureChatBySourceKey: %v", err)
	}
	cid2, err := s.EnsureChatBySourceKey(ctx, uid, "chat_app", key, "")
	if err != nil || cid2 != cid {
		t.Fatalf("chat get-or-create: cid=%q cid2=%q err=%v", cid, cid2, err)
	}

	// Distinct dashboard keys yield distinct conversations.
	d1, _ := s.EnsureChatBySourceKey(ctx, uid, SourceDashboard, ids.NewChat(time.Now()), "")
	d2, _ := s.EnsureChatBySourceKey(ctx, uid, SourceDashboard, ids.NewChat(time.Now()), "")
	if d1 == "" || d1 == d2 {
		t.Fatalf("EnsureChatBySourceKey should yield distinct ids: d1=%q d2=%q", d1, d2)
	}

	// AppendText assigns a monotonic per-chat seq.
	seq1, err := s.AppendText(ctx, cid, RoleUser, uid, "hello")
	if err != nil || seq1 != 1 {
		t.Fatalf("AppendText #1: seq=%d err=%v", seq1, err)
	}
	seq2, err := s.AppendText(ctx, cid, RoleAssistant, "", "hi there")
	if err != nil || seq2 != 2 {
		t.Fatalf("AppendText #2: seq=%d err=%v", seq2, err)
	}
	// seq is per-chat: a different chat restarts at 1.
	if seqOther, err := s.AppendText(ctx, d1, RoleUser, uid, "x"); err != nil || seqOther != 1 {
		t.Fatalf("AppendText other chat: seq=%d err=%v", seqOther, err)
	}

	// RecentMessages returns chronological order with content intact.
	msgs, err := s.RecentMessages(ctx, cid, 10)
	if err != nil {
		t.Fatalf("RecentMessages: %v", err)
	}
	if len(msgs) != 2 || msgs[0].Text != "hello" || msgs[1].Text != "hi there" ||
		msgs[0].Role != RoleUser || msgs[1].Role != RoleAssistant {
		t.Fatalf("RecentMessages unexpected: %+v", msgs)
	}

	if err := s.SetTitle(ctx, cid, "renamed"); err != nil {
		t.Fatalf("SetTitle: %v", err)
	}

	// RenameChatForOwner is the author-gated manual rename: the owner may set a
	// title, a non-owner is refused (ok=false, nil), and a malformed id is a miss.
	if ok, err := s.RenameChatForOwner(ctx, cid, idOfEmail(t, s, "alice@example.com"), "my chat"); err != nil || !ok {
		t.Fatalf("RenameChatForOwner by owner: ok=%v err=%v", ok, err)
	}
	if rec, _, err := s.ChatByRouteID(ctx, cid); err != nil || rec.Title != "my chat" {
		t.Fatalf("RenameChatForOwner did not persist: title=%q err=%v", rec.Title, err)
	}
	if ok, err := s.RenameChatForOwner(ctx, cid, idOfEmail(t, s, "carol@example.com"), "hijack"); err != nil || ok {
		t.Fatalf("RenameChatForOwner by non-owner: ok=%v err=%v (want ok=false, nil)", ok, err)
	}
	if ok, err := s.RenameChatForOwner(ctx, "not-a-uuid", idOfEmail(t, s, "alice@example.com"), "x"); err != nil || ok {
		t.Fatalf("RenameChatForOwner malformed id: ok=%v err=%v (want ok=false, nil)", ok, err)
	}

	// ReplaceTitle is the requested retitle: it overwrites the label but leaves
	// last_message_at alone, so the sidebar keeps its order.
	titled, _, err := s.ChatByRouteID(ctx, cid)
	if err != nil {
		t.Fatalf("ChatByRouteID: %v", err)
	}
	if err := s.ReplaceTitle(ctx, cid, "retitled"); err != nil {
		t.Fatalf("ReplaceTitle: %v", err)
	}
	if rec, _, err := s.ChatByRouteID(ctx, cid); err != nil || rec.Title != "retitled" || !rec.LastMessageAt.Equal(titled.LastMessageAt) {
		t.Fatalf("ReplaceTitle: title=%q last_message_at %v -> %v err=%v", rec.Title, titled.LastMessageAt, rec.LastMessageAt, err)
	}

	// ChatBySourceKey finds a chat by the key its vessel's session writes under.
	if rec, ok, err := s.ChatBySourceKey(ctx, "chat_app", key); err != nil || !ok || rec.ID != cid || rec.AuthorEmail != "alice@example.com" {
		t.Fatalf("ChatBySourceKey: %+v ok=%v err=%v", rec, ok, err)
	}
	if _, ok, err := s.ChatBySourceKey(ctx, "chat_app", "spaces/AAA|threads/none"); err != nil || ok {
		t.Fatalf("ChatBySourceKey for no chat: ok=%v err=%v (want false, nil)", ok, err)
	}

	// SetTitleIfUnset fills only an untitled chat, and never moves it in the sidebar.
	if ok, err := s.SetTitleIfUnset(ctx, "chat_app", key, "vessel title"); err != nil || ok {
		t.Fatalf("SetTitleIfUnset on a titled chat: ok=%v err=%v (want false, nil)", ok, err)
	}
	untitled, err := s.EnsureChatBySourceKey(ctx, uid, SourceDashboard, "session-untitled", "")
	if err != nil {
		t.Fatalf("ensure untitled chat: %v", err)
	}
	untitledRec, _, err := s.ChatByRouteID(ctx, untitled)
	if err != nil || untitledRec.Title != "" {
		t.Fatalf("untitled chat: title=%q err=%v", untitledRec.Title, err)
	}
	if ok, err := s.SetTitleIfUnset(ctx, SourceDashboard, "session-untitled", "vessel title"); err != nil || !ok {
		t.Fatalf("SetTitleIfUnset: ok=%v err=%v (want true, nil)", ok, err)
	}
	if rec, _, err := s.ChatByRouteID(ctx, untitled); err != nil || rec.Title != "vessel title" || !rec.LastMessageAt.Equal(untitledRec.LastMessageAt) {
		t.Fatalf("SetTitleIfUnset: title=%q last_message_at %v -> %v err=%v", rec.Title, untitledRec.LastMessageAt, rec.LastMessageAt, err)
	}
	if ok, err := s.SetTitleIfUnset(ctx, SourceDashboard, "session-untitled", "second guess"); err != nil || ok {
		t.Fatalf("SetTitleIfUnset twice: ok=%v err=%v (want false, nil)", ok, err)
	}

	// Chat lineage (Phase 10): a decomposition "baby chat" is keyed by its child
	// vessel name, looked up by (source, external_key), and parented under the
	// originating dashboard chat. ChatsForUser reflects ParentChatID.
	parentChat, err := s.EnsureChatBySourceKey(ctx, uid, SourceDashboard, "session-parent", "feature")
	if err != nil {
		t.Fatalf("ensure parent chat: %v", err)
	}
	if got, err := s.ChatIDBySourceKey(ctx, SourceDashboard, "session-parent"); err != nil || got != parentChat {
		t.Fatalf("ChatIDBySourceKey: got=%q want=%q err=%v", got, parentChat, err)
	}
	if got, err := s.ChatIDBySourceKey(ctx, SourceDashboard, "no-such-vessel"); err != nil || got != "" {
		t.Fatalf("ChatIDBySourceKey miss: got=%q err=%v (want empty, nil)", got, err)
	}

	// A GitHub relay for a PR opened from a fork must land in that fork's chat,
	// not the host vessel's default conversation.
	forkChat, err := s.EnsureChatOnVessel(ctx, uid, SourceDashboard, "chat-review-fork", "session-parent", "fork")
	if err != nil {
		t.Fatalf("ensure fork chat: %v", err)
	}
	if _, err := s.AppendBySourceKey(ctx, SourceDashboard, "chat-review-fork", AppendInput{Role: RoleUser, Text: "review posted", Origin: OriginVCS, Sender: "reviewer"}); err != nil {
		t.Fatalf("AppendBySourceKey: %v", err)
	}
	forkMessages, err := s.RecentMessages(ctx, forkChat, 10)
	if err != nil || len(forkMessages) != 1 || forkMessages[0].Text != "review posted" || forkMessages[0].Origin != OriginVCS {
		t.Fatalf("fork relay messages = %+v, err=%v", forkMessages, err)
	}
	parentMessages, err := s.RecentMessages(ctx, parentChat, 10)
	if err != nil || len(parentMessages) != 0 {
		t.Fatalf("default chat received fork relay: %+v, err=%v", parentMessages, err)
	}

	// An agent's change lands in the calling chat as a system note carrying its payload.
	act := MsgAction{Kind: ActionPackPublish, Pack: "team/demo", Rev: 2}
	if err := s.AppendAction(ctx, SourceDashboard, "chat-review-fork", "Published `team/demo` r2", act); err != nil {
		t.Fatalf("AppendAction: %v", err)
	}
	if err := s.AppendAction(ctx, SourceDashboard, "no-such-chat", "dropped", act); err != nil {
		t.Fatalf("AppendAction without a chat should be a no-op: %v", err)
	}
	page, _, err := s.MessagePage(ctx, forkChat, 0, 10)
	if err != nil || len(page) != 2 {
		t.Fatalf("fork messages after action = %+v, err=%v", page, err)
	}
	if m := page[1]; m.Role != RoleSystem || m.Origin != OriginAction || m.Action == nil || *m.Action != act {
		t.Fatalf("action note = %+v", m)
	}

	childChat, err := s.EnsureChatBySourceKey(ctx, uid, SourceDashboard, "node-baby1", "subtask")
	if err != nil {
		t.Fatalf("ensure child chat: %v", err)
	}
	if err := s.SetChatParent(ctx, childChat, parentChat); err != nil {
		t.Fatalf("SetChatParent: %v", err)
	}
	lineage, err := s.ChatsForUser(ctx, idOfEmail(t, s, "alice@example.com"), 100, 0)
	if err != nil {
		t.Fatalf("ChatsForUser lineage: %v", err)
	}
	var sawChild, sawParent bool
	for _, c := range lineage {
		if c.ID == childChat {
			sawChild = true
			if c.ParentChatID != parentChat {
				t.Fatalf("child ParentChatID=%q want %q", c.ParentChatID, parentChat)
			}
		}
		if c.ID == parentChat {
			sawParent = true
			if c.ParentChatID != "" {
				t.Fatalf("parent should be top-level, got ParentChatID=%q", c.ParentChatID)
			}
		}
	}
	if !sawChild || !sawParent {
		t.Fatalf("expected both parent and child in list: parent=%v child=%v", sawParent, sawChild)
	}
	now := time.Now()
	for _, w := range []struct {
		since, until time.Time
		byActivity   bool
		want         bool
	}{
		{now.Add(-time.Hour), now.Add(time.Hour), false, true}, {now.Add(time.Hour), time.Time{}, false, false},
		{time.Time{}, now.Add(-time.Hour), false, false}, {now.Add(-time.Hour), time.Time{}, true, true},
		{now.Add(time.Hour), time.Time{}, true, false}, {time.Time{}, now.Add(-time.Hour), true, false},
	} {
		got, err := s.OwnChatsBetween(ctx, idOfEmail(t, s, "alice@example.com"), w.since, w.until, w.byActivity, 100, 0)
		if err != nil || containsChatID(got, childChat) != w.want {
			t.Fatalf("OwnChatsBetween(%v, %v, %v) has child = %v; want %v (err %v)", w.since, w.until, w.byActivity, !w.want, w.want, err)
		}
	}
	for _, q := range []struct {
		sql  string
		args []any
	}{
		{`INSERT INTO vessels (name, owner_id) VALUES ('ves-recap', $1)`, []any{uid}},
		{`INSERT INTO prs (vessel, repo, number, state, url) VALUES ('ves-recap', 'o/r', 7, 'merged', 'https://example.com/7')`, nil},
		{`UPDATE chats SET vessel = 'ves-recap' WHERE id = $1`, []any{childChat}},
	} {
		if _, err := database.Pool.Exec(ctx, q.sql, q.args...); err != nil {
			t.Fatalf("give the child chat a PR: %v", err)
		}
	}
	own, err := s.OwnChatsBetween(ctx, uid, time.Time{}, time.Time{}, false, 100, 0)
	if i := slices.IndexFunc(own, func(c ChatSummary) bool { return c.ID == childChat }); err != nil || i < 0 ||
		len(own[i].PRs) != 1 || own[i].PRs[0] != (VesselPR{Repo: "o/r", Number: 7, State: "merged", URL: "https://example.com/7"}) {
		t.Fatalf("OwnChatsBetween must carry the vessel's PRs: %+v err=%v", own, err)
	}

	// ChatByRouteID resolves a chat un-gated by either route-id form — its UUID,
	// or a dashboard chat's vessel-name external key — for the cross-user open
	// (the web layer applies the feature gate on top). cid is the external chat with
	// the "hello"/"hi there" transcript; parentChat is the dashboard chat keyed on
	// "session-parent".
	if rec, ok, err := s.ChatByRouteID(ctx, cid); err != nil || !ok {
		t.Fatalf("ChatByRouteID by uuid: ok=%v err=%v", ok, err)
	} else if rec.AuthorEmail != "alice@example.com" || rec.Source != "chat_app" || rec.ExternalKey != key || rec.Preview != "hello" || rec.Archived {
		t.Fatalf("ChatByRouteID by uuid unexpected: %+v", rec)
	}
	// New chats are minted as public ids; a chat opened on an existing vessel takes its session key
	// as its id; an older chat keeps its uuid, which still resolves in any case.
	if !ids.IsChat(cid) {
		t.Fatalf("new chat id %q is not a public id", cid)
	}
	extraKey := ids.NewChat(time.Now())
	if id, err := s.EnsureChatOnVessel(ctx, uid, SourceDashboard, extraKey, "session-parent", ""); err != nil || id != extraKey {
		t.Fatalf("EnsureChatOnVessel = %q, %v; want the session key %q as its id", id, err, extraKey)
	}
	const legacy = "9f42b374-d034-457d-b877-4b72684f9d37"
	if _, err := database.Pool.Exec(ctx, `INSERT INTO chats (id, author_id, source, external_key) VALUES ($1, $2, 'dashboard', 'legacy-uuid')`,
		legacy, uid); err != nil {
		t.Fatalf("insert legacy chat: %v", err)
	}
	if rec, ok, err := s.ChatByRouteID(ctx, strings.ToUpper(legacy)); err != nil || !ok || rec.ID != legacy {
		t.Fatalf("ChatByRouteID by legacy uuid: id=%q ok=%v err=%v", rec.ID, ok, err)
	}
	if rec, ok, err := s.ChatByRouteID(ctx, "session-parent"); err != nil || !ok || rec.ID != parentChat {
		t.Fatalf("ChatByRouteID by external key: id=%q ok=%v err=%v (want %q)", rec.ID, ok, err, parentChat)
	}
	if _, err := s.ClaimChatVessel(ctx, cid, "", "session-external"); err != nil {
		t.Fatal(err)
	}
	if rec, ok, err := s.ChatByRouteID(ctx, "session-external"); err != nil || !ok || rec.ID != cid {
		t.Fatalf("ChatByRouteID by thread vessel: id=%q ok=%v err=%v (want %q)", rec.ID, ok, err, cid)
	}
	if _, ok, err := s.ChatByRouteID(ctx, "no-such-vessel"); err != nil || ok {
		t.Fatalf("ChatByRouteID miss: ok=%v err=%v (want ok=false, nil)", ok, err)
	}

	// Messages is the un-gated transcript read backing the feature-gated endpoints.
	// It also resolves each turn's author (who sent it through the gateway) so a
	// shared chat can attribute user turns; authorless turns read as empty.
	if tx, err := s.Messages(ctx, cid); err != nil || len(tx) != 2 || tx[0].Text != "hello" || tx[1].Text != "hi there" {
		t.Fatalf("Messages: %+v err=%v", tx, err)
	} else if tx[0].AuthorEmail != "alice@example.com" || tx[0].AuthorName != "Alice" {
		t.Fatalf("Messages user-turn author: email=%q name=%q", tx[0].AuthorEmail, tx[0].AuthorName)
	} else if tx[1].AuthorEmail != "" || tx[1].AuthorName != "" {
		t.Fatalf("Messages assistant turn must be authorless: email=%q name=%q", tx[1].AuthorEmail, tx[1].AuthorName)
	}

	// DashboardChatVessels reports which vessel names have an addressable dashboard
	// chat — viewer-independent, for the board's Open-chat affordance. Both
	// dashboard chats are still active here; the external key is never reported.
	if set, err := s.DashboardChatVessels(ctx, []string{"session-parent", "node-baby1", key, "nope"}); err != nil {
		t.Fatalf("DashboardChatVessels: %v", err)
	} else if !set["session-parent"] || !set["node-baby1"] || set[key] || set["nope"] {
		t.Fatalf("DashboardChatVessels unexpected: %+v", set)
	}

	for _, email := range []string{"alice@example.com", "carol@example.com"} {
		if _, err := s.EnsureUser(ctx, email, ""); err != nil {
			t.Fatal(err)
		}
	}

	// ArchiveChatTreeForOwner soft-deletes a chat and its decomposition subtree:
	// owner-gated, drops them from the active list, idempotent. d1 is one of
	// Alice's leaf dashboard chats; parentChat has one baby chat (childChat).
	before, err := s.ChatsForUser(ctx, idOfEmail(t, s, "alice@example.com"), 100, 0)
	if err != nil {
		t.Fatalf("ChatsForUser: %v", err)
	}
	if !containsChatID(before, d1) {
		t.Fatalf("expected active chats to include %q before archive: %+v", d1, before)
	}
	// A non-owner can't archive it (carol exists via EnsureUser above).
	if _, ok, err := s.ArchiveChatTreeForOwner(ctx, d1, idOfEmail(t, s, "carol@example.com")); err != nil || ok {
		t.Fatalf("ArchiveChatTreeForOwner by non-owner: ok=%v err=%v (want ok=false, nil)", ok, err)
	}
	if after, err := s.ChatsForUser(ctx, idOfEmail(t, s, "alice@example.com"), 100, 0); err != nil || !containsChatID(after, d1) {
		t.Fatalf("a non-owner archive must not have touched the chat: present=%v err=%v", containsChatID(after, d1), err)
	}
	// The owner can; a leaf chat yields exactly one host (itself).
	hosts, ok, err := s.ArchiveChatTreeForOwner(ctx, d1, idOfEmail(t, s, "alice@example.com"))
	if err != nil || !ok || len(hosts) != 1 || hosts[0].Source != SourceDashboard {
		t.Fatalf("ArchiveChatTreeForOwner leaf: hosts=%+v ok=%v err=%v", hosts, ok, err)
	}
	// It's gone from the active list now.
	after, err := s.ChatsForUser(ctx, idOfEmail(t, s, "alice@example.com"), 100, 0)
	if err != nil {
		t.Fatalf("ChatsForUser after archive: %v", err)
	}
	if containsChatID(after, d1) {
		t.Fatalf("archived chat %q should not appear in the active list: %+v", d1, after)
	}
	if own, err := s.OwnChatsBetween(ctx, idOfEmail(t, s, "alice@example.com"), time.Time{}, time.Time{}, true, 100, 0); err != nil ||
		!slices.ContainsFunc(own, func(c ChatSummary) bool { return c.ID == d1 && c.Status == StatusArchived }) {
		t.Fatalf("OwnChatsBetween must still list archived %q as archived: %+v err=%v", d1, own, err)
	}
	// It still hydrates, flagged Archived — a deleted chat's transcript stays
	// readable, and that flag is what names deletion instead of blaming retention.
	if rec, ok, err := s.ChatByRouteID(ctx, d1); err != nil || !ok || !rec.Archived {
		t.Fatalf("ChatByRouteID after archive: archived=%v ok=%v err=%v", rec.Archived, ok, err)
	}
	// Idempotent: re-archiving an owned chat still reports ok.
	if _, ok, err := s.ArchiveChatTreeForOwner(ctx, d1, idOfEmail(t, s, "alice@example.com")); err != nil || !ok {
		t.Fatalf("ArchiveChatTreeForOwner idempotent: ok=%v err=%v", ok, err)
	}
	// A malformed id is a clean not-found, not a server error.
	if _, ok, err := s.ArchiveChatTreeForOwner(ctx, "not-a-uuid", idOfEmail(t, s, "alice@example.com")); err != nil || ok {
		t.Fatalf("ArchiveChatTreeForOwner malformed id: ok=%v err=%v", ok, err)
	}

	// Cascade: archiving the parent must also archive its baby chat and return a
	// host for each. Both parentChat and childChat are still active here.
	treeHosts, ok, err := s.ArchiveChatTreeForOwner(ctx, parentChat, idOfEmail(t, s, "alice@example.com"))
	if err != nil || !ok {
		t.Fatalf("ArchiveChatTreeForOwner subtree: ok=%v err=%v", ok, err)
	}
	if len(treeHosts) != 2 {
		t.Fatalf("ArchiveChatTreeForOwner subtree: got %d hosts, want 2 (root + baby chat): %+v", len(treeHosts), treeHosts)
	}
	afterTree, err := s.ChatsForUser(ctx, idOfEmail(t, s, "alice@example.com"), 100, 0)
	if err != nil {
		t.Fatalf("ChatsForUser after subtree archive: %v", err)
	}
	if containsChatID(afterTree, parentChat) || containsChatID(afterTree, childChat) {
		t.Fatalf("archived subtree should be gone: parent=%v child=%v", containsChatID(afterTree, parentChat), containsChatID(afterTree, childChat))
	}
	// Idempotent re-delete: the child is already archived (skipped), so only the
	// root host comes back.
	if reHosts, ok, err := s.ArchiveChatTreeForOwner(ctx, parentChat, idOfEmail(t, s, "alice@example.com")); err != nil || !ok || len(reHosts) != 1 {
		t.Fatalf("ArchiveChatTreeForOwner subtree idempotent: hosts=%d ok=%v err=%v (want 1)", len(reHosts), ok, err)
	}

	// A sent upload belongs to the message that named it, and only its author's message claims it.
	s.Attachments = blobstore.NewMemory()
	sent, err := s.SaveAttachment(ctx, uid, "image/png", "sent.png", []byte("\x89PNGfake"))
	if err != nil {
		t.Fatalf("SaveAttachment: %v", err)
	}
	otherID, err := s.EnsureUser(ctx, "attach-other@example.com", "Other")
	if err != nil {
		t.Fatal(err)
	}
	msgOf := func() (owner string) {
		t.Helper()
		if err := database.Pool.QueryRow(ctx, `SELECT coalesce((SELECT m.author_id::text FROM message_attachments a
			JOIN messages m ON m.id = a.message_id AND m.created_at = a.message_created_at WHERE a.id = $1), '')`, sent).Scan(&owner); err != nil {
			t.Fatal(err)
		}
		return owner
	}
	if _, err := s.Append(ctx, cid, AppendInput{Role: RoleUser, AuthorID: otherID, Text: "not mine", Images: []MsgImage{{ID: sent}}}); err != nil {
		t.Fatal(err)
	}
	if got := msgOf(); got != "" {
		t.Fatalf("another author's message claimed the upload: %q", got)
	}
	if _, err := s.Append(ctx, cid, AppendInput{Role: RoleUser, AuthorID: uid, Text: "with image", Images: []MsgImage{{ID: sent}}}); err != nil {
		t.Fatal(err)
	}
	if got := msgOf(); got != uid {
		t.Fatalf("upload belongs to message by %q, want %q", got, uid)
	}

	// --- Chat sharing (000029): surface a chat to a teammate -------------------
	// A fresh dashboard chat owned by alice, shared with carol. Sharing is
	// author-gated, idempotent, and additive to the open-by-link read model.
	shareChat, err := s.EnsureChatBySourceKey(ctx, uid, SourceDashboard, ids.NewChat(time.Now()), "")
	if err != nil {
		t.Fatalf("EnsureChatBySourceKey for share: %v", err)
	}
	// A non-author cannot share (ok=false, no row created).
	if ok, err := s.ShareChatWith(ctx, shareChat, idOfEmail(t, s, "carol@example.com"), idOfEmail(t, s, "alice@example.com"), ShareCollaborator); err != nil || ok {
		t.Fatalf("ShareChatWith by non-author: ok=%v err=%v (want ok=false)", ok, err)
	}
	// The author shares with carol; re-sharing is idempotent and self-share no-ops.
	if ok, err := s.ShareChatWith(ctx, shareChat, idOfEmail(t, s, "alice@example.com"), idOfEmail(t, s, "carol@example.com"), ShareCollaborator); err != nil || !ok {
		t.Fatalf("ShareChatWith: ok=%v err=%v", ok, err)
	}
	if ok, err := s.ShareChatWith(ctx, shareChat, idOfEmail(t, s, "alice@example.com"), idOfEmail(t, s, "carol@example.com"), ShareCollaborator); err != nil || !ok {
		t.Fatalf("ShareChatWith idempotent: ok=%v err=%v", ok, err)
	}
	if ok, err := s.ShareChatWith(ctx, shareChat, idOfEmail(t, s, "alice@example.com"), idOfEmail(t, s, "alice@example.com"), ShareCollaborator); err != nil || !ok {
		t.Fatalf("ShareChatWith self: ok=%v err=%v", ok, err)
	}
	if recips, err := s.ListShareRecipients(ctx, shareChat); err != nil || len(recips) != 1 || recips[0].Email != "carol@example.com" ||
		recips[0].SharedBy.Email != "alice@example.com" || recips[0].SharedAt.IsZero() {
		t.Fatalf("ListShareRecipients: %+v err=%v (want [carol], shared by alice)", recips, err)
	}
	// The shared chat now appears in carol's feed tagged with the owner's email
	// (so the UI shows alice's avatar), but NOT in her own-chats list.
	var sharedRow *ChatSummary
	carolFeed, err := s.ChatsForUser(ctx, idOfEmail(t, s, "carol@example.com"), 100, 0)
	if err != nil {
		t.Fatalf("ChatsForUser carol: %v", err)
	}
	for i := range carolFeed {
		if carolFeed[i].ID == shareChat {
			sharedRow = &carolFeed[i]
		}
	}
	if sharedRow == nil || sharedRow.OwnerEmail != "alice@example.com" || sharedRow.ViewOnly {
		t.Fatalf("shared row in carol's feed: %+v (want OwnerEmail alice@example.com, not view-only)", sharedRow)
	}
	if own, err := s.OwnChatsBetween(ctx, idOfEmail(t, s, "carol@example.com"), time.Time{}, time.Time{}, false, 100, 0); err != nil || containsChatID(own, shareChat) {
		t.Fatalf("OwnChatsBetween carol lists alice's shared chat: %v", err)
	}
	for _, role := range []string{ShareViewer, ShareCollaborator} {
		if ok, err := s.ShareChatWith(ctx, shareChat, idOfEmail(t, s, "alice@example.com"), idOfEmail(t, s, "carol@example.com"), role); err != nil || !ok {
			t.Fatalf("ShareChatWith %s: ok=%v err=%v", role, ok, err)
		}
		feed, err := s.ChatsForUser(ctx, idOfEmail(t, s, "carol@example.com"), 100, 0)
		if err != nil {
			t.Fatalf("ChatsForUser carol as %s: %v", role, err)
		}
		for _, c := range feed {
			if c.ID == shareChat && c.ViewOnly != (role == ShareViewer) {
				t.Fatalf("carol as %s: ViewOnly=%v", role, c.ViewOnly)
			}
		}
	}
	// The owner's own feed carries the chat with no owner tag.
	aliceFeed, err := s.ChatsForUser(ctx, idOfEmail(t, s, "alice@example.com"), 100, 0)
	if err != nil {
		t.Fatalf("ChatsForUser alice: %v", err)
	}
	for i := range aliceFeed {
		if aliceFeed[i].ID == shareChat && aliceFeed[i].OwnerEmail != "" {
			t.Fatalf("owner's own row must have empty OwnerEmail, got %q", aliceFeed[i].OwnerEmail)
		}
	}
	// Carol dismisses the shared chat: her share is removed, the chat untouched.
	if removed, err := s.RemoveChatShareForRecipient(ctx, shareChat, idOfEmail(t, s, "carol@example.com")); err != nil || !removed {
		t.Fatalf("RemoveChatShareForRecipient: removed=%v err=%v", removed, err)
	}
	if carolFeed2, err := s.ChatsForUser(ctx, idOfEmail(t, s, "carol@example.com"), 100, 0); err != nil || containsChatID(carolFeed2, shareChat) {
		t.Fatalf("dismissed shared chat must leave carol's feed: %v", err)
	}
	// Author un-share round-trips.
	if _, err := s.EnsureUser(ctx, "dave@example.com", "Dave"); err != nil {
		t.Fatalf("EnsureUser dave: %v", err)
	}
	if ok, err := s.ShareChatWith(ctx, shareChat, idOfEmail(t, s, "alice@example.com"), idOfEmail(t, s, "dave@example.com"), ShareCollaborator); err != nil || !ok {
		t.Fatalf("ShareChatWith dave: ok=%v err=%v", ok, err)
	}
	if ok, removed, err := s.UnshareChatWith(ctx, shareChat, idOfEmail(t, s, "alice@example.com"), idOfEmail(t, s, "dave@example.com")); err != nil || !ok || !removed {
		t.Fatalf("UnshareChatWith: ok=%v removed=%v err=%v", ok, removed, err)
	}
	if recips, err := s.ListShareRecipients(ctx, shareChat); err != nil || len(recips) != 0 {
		t.Fatalf("ListShareRecipients after unshare: %+v err=%v (want empty)", recips, err)
	}

	// --- Chat ownership transfer (reassign): hand a dedicated chat to a teammate -
	// A dashboard chat owned by alice, keyed on its vessel name (the 1:1 chat that
	// backs a reassignable session).
	const reassignVessel = "session-reassign-me"
	reChat, err := s.EnsureChatBySourceKey(ctx, uid, SourceDashboard, reassignVessel, "reassign me")
	if err != nil {
		t.Fatalf("EnsureChatBySourceKey for reassign: %v", err)
	}
	// An unknown target and a reassign-to-self are both clean no-ops.
	if moved, err := s.ReassignChatByVessel(ctx, reassignVessel, idOfEmail(t, s, "nobody@example.com")); err != nil || moved {
		t.Fatalf("ReassignChatByVessel unknown target: moved=%v err=%v (want moved=false)", moved, err)
	}
	if moved, err := s.ReassignChatByVessel(ctx, reassignVessel, idOfEmail(t, s, "alice@example.com")); err != nil || moved {
		t.Fatalf("ReassignChatByVessel to self: moved=%v err=%v (want moved=false)", moved, err)
	}
	// Carol pulls the chat into her own list first (a self-share), which the hand-off turns into a real share.
	if ok, err := s.AddChatToOwnList(ctx, reChat, VisibilityPrivate, idOfEmail(t, s, "carol@example.com")); err != nil || !ok {
		t.Fatalf("AddChatToOwnList carol (reassign setup): ok=%v err=%v", ok, err)
	}
	// Each hand-off makes the new owner the author and leaves the previous one an editor in their feed.
	for _, step := range []struct{ from, to string }{
		{"alice@example.com", "carol@example.com"},
		{"carol@example.com", "dave@example.com"},
	} {
		if moved, err := s.ReassignChatByVessel(ctx, reassignVessel, idOfEmail(t, s, step.to)); err != nil || !moved {
			t.Fatalf("ReassignChatByVessel to %s: moved=%v err=%v (want moved=true)", step.to, moved, err)
		}
		for email, wantOwner := range map[string]string{step.from: step.to, step.to: ""} {
			feed, err := s.ChatsForUser(ctx, idOfEmail(t, s, email), 100, 0)
			if err != nil {
				t.Fatal(err)
			}
			var row *ChatSummary
			for i := range feed {
				if feed[i].ID == reChat {
					row = &feed[i]
				}
			}
			if row == nil || row.OwnerEmail != wantOwner || row.ViewOnly {
				t.Fatalf("after hand-off to %s, %s's row = %+v (want owner %q, editable)", step.to, email, row, wantOwner)
			}
		}
	}

	// --- Self-service "Add to my list" (AddChatToOwnList / ChatRecordInUserList) ------
	shareRec, found, err := s.ChatByRouteID(ctx, shareChat)
	if err != nil || !found {
		t.Fatalf("ChatByRouteID(%s): found=%v err=%v", shareChat, found, err)
	}
	if in, err := s.ChatRecordInUserList(ctx, shareRec, idOfEmail(t, s, "carol@example.com")); err != nil || in {
		t.Fatalf("ChatRecordInUserList carol before add: in=%v err=%v (want false)", in, err)
	}
	if in, err := s.ChatRecordInUserList(ctx, shareRec, idOfEmail(t, s, "alice@example.com")); err != nil || !in {
		t.Fatalf("ChatRecordInUserList author: in=%v err=%v (want true)", in, err)
	}
	if err := s.SetChatVisibility(ctx, shareRec.ID, VisibilityOrg); err != nil {
		t.Fatal(err)
	}
	if ok, err := s.AddChatToOwnList(ctx, shareChat, VisibilityOrg, idOfEmail(t, s, "carol@example.com")); err != nil || !ok {
		t.Fatalf("AddChatToOwnList carol: ok=%v err=%v", ok, err)
	}
	if ok, err := s.AddChatToOwnList(ctx, shareChat, VisibilityPrivate, idOfEmail(t, s, "carol@example.com")); err != nil || !ok {
		t.Fatalf("AddChatToOwnList carol idempotent: ok=%v err=%v", ok, err)
	}
	if ok, err := s.AddChatToOwnList(ctx, shareChat, VisibilityPrivate, idOfEmail(t, s, "alice@example.com")); err != nil || !ok {
		t.Fatalf("AddChatToOwnList author no-op: ok=%v err=%v", ok, err)
	}
	if in, err := s.ChatRecordInUserList(ctx, shareRec, idOfEmail(t, s, "carol@example.com")); err != nil || !in {
		t.Fatalf("ChatRecordInUserList carol after add: in=%v err=%v (want true)", in, err)
	}
	if carolFeed3, err := s.ChatsForUser(ctx, idOfEmail(t, s, "carol@example.com"), 100, 0); err != nil || !containsChatID(carolFeed3, shareChat) {
		t.Fatalf("self-added chat must appear in carol's feed: %v", err)
	}
	if _, _, err := s.RemoveChatFromOwnList(ctx, shareChat, idOfEmail(t, s, "carol@example.com")); err != nil {
		t.Fatalf("RemoveChatFromOwnList carol before stale add: %v", err)
	}
	if err := s.SetChatVisibility(ctx, shareRec.ID, VisibilityPrivate); err != nil {
		t.Fatal(err)
	}
	if ok, err := s.AddChatToOwnList(ctx, shareChat, VisibilityOrg, idOfEmail(t, s, "carol@example.com")); err != nil || !ok {
		t.Fatalf("AddChatToOwnList stale visibility: ok=%v err=%v", ok, err)
	}
	if in, err := s.ChatRecordInUserList(ctx, shareRec, idOfEmail(t, s, "carol@example.com")); err != nil || in {
		t.Fatalf("a self-add checked against a visibility the chat no longer has must insert nothing: in=%v err=%v", in, err)
	}
	if ok, err := s.AddChatToOwnList(ctx, shareChat, VisibilityPrivate, idOfEmail(t, s, "carol@example.com")); err != nil || !ok {
		t.Fatalf("AddChatToOwnList carol re-add: ok=%v err=%v", ok, err)
	}
	if feed, err := s.ChatsForUser(ctx, idOfEmail(t, s, "carol@example.com"), 100, 0); err != nil || containsChatID(feed, shareChat) {
		t.Fatalf("a self-added private chat with nothing else behind it must stay out of the feed: %v", err)
	}
	if ok, err := s.AddChatToOwnList(ctx, "00000000-0000-0000-0000-000000000000", VisibilityPrivate, idOfEmail(t, s, "carol@example.com")); err != nil || ok {
		t.Fatalf("AddChatToOwnList unknown chat: ok=%v err=%v (want ok=false)", ok, err)
	}

	// --- Self-service "Remove from my list" (RemoveChatFromOwnList) ------------
	if found, isAuthor, err := s.RemoveChatFromOwnList(ctx, shareChat, idOfEmail(t, s, "carol@example.com")); err != nil || !found || isAuthor {
		t.Fatalf("RemoveChatFromOwnList carol: found=%v isAuthor=%v err=%v", found, isAuthor, err)
	}
	if in, err := s.ChatRecordInUserList(ctx, shareRec, idOfEmail(t, s, "carol@example.com")); err != nil || in {
		t.Fatalf("ChatRecordInUserList carol after remove: in=%v err=%v (want false)", in, err)
	}
	if aliceStill, err := s.ChatsForUser(ctx, idOfEmail(t, s, "alice@example.com"), 100, 0); err != nil || !containsChatID(aliceStill, shareChat) {
		t.Fatalf("removing a recipient must leave the owner's chat in place: %v", err)
	}
	if found, isAuthor, err := s.RemoveChatFromOwnList(ctx, shareChat, idOfEmail(t, s, "carol@example.com")); err != nil || !found || isAuthor {
		t.Fatalf("RemoveChatFromOwnList idempotent: found=%v isAuthor=%v err=%v", found, isAuthor, err)
	}
	if found, isAuthor, err := s.RemoveChatFromOwnList(ctx, shareChat, idOfEmail(t, s, "alice@example.com")); err != nil || !found || !isAuthor {
		t.Fatalf("RemoveChatFromOwnList author: found=%v isAuthor=%v err=%v (want isAuthor=true)", found, isAuthor, err)
	}
	if in, err := s.ChatRecordInUserList(ctx, shareRec, idOfEmail(t, s, "alice@example.com")); err != nil || !in {
		t.Fatalf("author's chat must stay in their list: in=%v err=%v", in, err)
	}
	if found, _, err := s.RemoveChatFromOwnList(ctx, "00000000-0000-0000-0000-000000000000", idOfEmail(t, s, "carol@example.com")); err != nil || found {
		t.Fatalf("RemoveChatFromOwnList unknown chat: found=%v err=%v (want found=false)", found, err)
	}
}

// TestEnsureUserNormalizesEmailIntegration pins the fix for the cross-store
// duplicate-user bug: user email is the natural key of the (case-sensitive)
// users table, so a store that materializes or looks up a user without
// canonicalizing the email would create a second row for the same person when
// they arrive with different casing. EnsureUser must dedup on a case-folded
// email (write), and the by-email read paths must resolve the same row (read) —
// matching how productitems normalizes, so all stores converge on one row.
func TestEnsureUserNormalizesEmailIntegration(t *testing.T) {
	ctx := context.Background()
	database := dbtest.OpenDB(t)
	s := New(database)

	// Write: two casings of the same address resolve to one user row.
	uid, err := s.EnsureUser(ctx, "Zed@Example.com", "Zed")
	if err != nil || uid == "" {
		t.Fatalf("EnsureUser mixed case: uid=%q err=%v", uid, err)
	}
	uid2, err := s.EnsureUser(ctx, "zed@example.com", "Zed Lower")
	if err != nil || uid2 != uid {
		t.Fatalf("EnsureUser must dedup on case-folded email: uid=%q uid2=%q err=%v", uid, uid2, err)
	}

	// Read: a by-email lookup in yet another casing finds that same user's chats.
	cid, err := s.EnsureChatBySourceKey(ctx, uid, SourceDashboard, ids.NewChat(time.Now()), "")
	if err != nil || cid == "" {
		t.Fatalf("EnsureChatBySourceKey: cid=%q err=%v", cid, err)
	}
	chats, err := s.ChatsForUser(ctx, idOfEmail(t, s, "ZED@EXAMPLE.COM"), 0, 0)
	if err != nil {
		t.Fatalf("ChatsForUser: %v", err)
	}
	if !containsChatID(chats, cid) {
		t.Fatalf("ChatsForUser must normalize the lookup email; chat %q missing from %+v", cid, chats)
	}
}

// TestChatUnreadLifecycleIntegration walks the sidebar's unread state end to
// end against a real Postgres: a finished agent turn raises it, opening the chat
// clears it, "mark as unread" restores it, and — the part a single-user test
// would miss — each participant of a shared chat carries their own marker.
func TestChatUnreadLifecycleIntegration(t *testing.T) {
	ctx := context.Background()
	database := dbtest.OpenDB(t)
	s := New(database)

	const owner, reader = "unread-owner@example.com", "unread-reader@example.com"
	uid, err := s.EnsureUser(ctx, owner, "Owner")
	if err != nil {
		t.Fatalf("EnsureUser owner: %v", err)
	}
	if _, err := s.EnsureUser(ctx, reader, "Reader"); err != nil {
		t.Fatalf("EnsureUser reader: %v", err)
	}
	const key = "session-unread"
	cid, err := s.EnsureChatBySourceKey(ctx, uid, SourceDashboard, key, "unread test")
	if err != nil {
		t.Fatalf("EnsureChatBySourceKey: %v", err)
	}

	// unreadFor reports the chat's unread flag as email's sidebar feed sees it.
	unreadFor := func(t *testing.T, email string) bool {
		t.Helper()
		chats, err := s.ChatsForUser(ctx, idOfEmail(t, s, email), 100, 0)
		if err != nil {
			t.Fatalf("ChatsForUser %s: %v", email, err)
		}
		for _, c := range chats {
			if c.ID == cid {
				return c.Unread
			}
		}
		t.Fatalf("chat %q missing from %s's feed", cid, email)
		return false
	}

	// A chat the agent has never finished a turn in is calm.
	if unreadFor(t, owner) {
		t.Fatal("a chat with no finished agent turn must not be unread")
	}
	// A turn ending raises it — and only for a chat the key actually names.
	if err := s.MarkAgentTurn(ctx, SourceDashboard, key); err != nil {
		t.Fatalf("MarkAgentTurn: %v", err)
	}
	if !unreadFor(t, owner) {
		t.Fatal("a finished agent turn must leave the chat unread")
	}
	// Opening it clears it; re-reading is idempotent.
	if ok, err := s.SetChatRead(ctx, cid, idOfEmail(t, s, owner), true); err != nil || !ok {
		t.Fatalf("SetChatRead(read): ok=%v err=%v", ok, err)
	}
	if unreadFor(t, owner) {
		t.Fatal("reading the chat must clear unread")
	}
	if ok, err := s.SetChatRead(ctx, cid, idOfEmail(t, s, owner), true); err != nil || !ok {
		t.Fatalf("SetChatRead(read) twice: ok=%v err=%v", ok, err)
	}
	if unreadFor(t, owner) {
		t.Fatal("re-reading must stay read")
	}
	// "Mark as unread" puts it back, and it stays back across a re-list.
	if ok, err := s.SetChatRead(ctx, cid, idOfEmail(t, s, owner), false); err != nil || !ok {
		t.Fatalf("SetChatRead(unread): ok=%v err=%v", ok, err)
	}
	if !unreadFor(t, owner) {
		t.Fatal("mark-as-unread must restore unread")
	}

	// A shared chat tracks each participant separately: the recipient starts
	// behind on the same turn and reading it doesn't touch the owner's marker.
	if ok, err := s.ShareChatWith(ctx, cid, idOfEmail(t, s, owner), idOfEmail(t, s, reader), ShareCollaborator); err != nil || !ok {
		t.Fatalf("ShareChatWith: ok=%v err=%v", ok, err)
	}
	if !unreadFor(t, reader) {
		t.Fatal("recipient must inherit the unfinished-reading state, not the owner's")
	}
	if ok, err := s.SetChatRead(ctx, cid, idOfEmail(t, s, reader), true); err != nil || !ok {
		t.Fatalf("SetChatRead(reader): ok=%v err=%v", ok, err)
	}
	if unreadFor(t, reader) || !unreadFor(t, owner) {
		t.Fatal("read markers must be per-user")
	}
	// The share and the read marker share one row: dropping the share keeps the marker.
	if ok, removed, err := s.UnshareChatWith(ctx, cid, idOfEmail(t, s, owner), idOfEmail(t, s, reader)); err != nil || !ok || !removed {
		t.Fatalf("UnshareChatWith: ok=%v removed=%v err=%v", ok, removed, err)
	}
	cidRec, found, err := s.ChatByRouteID(ctx, cid)
	if err != nil || !found {
		t.Fatalf("ChatByRouteID(%s): found=%v err=%v", cid, found, err)
	}
	if in, err := s.ChatRecordInUserList(ctx, cidRec, idOfEmail(t, s, reader)); err != nil || in {
		t.Fatalf("an unshared chat must leave the reader's list: in=%v err=%v", in, err)
	}
	if err := s.SetChatVisibility(ctx, cidRec.ID, VisibilityOrg); err != nil {
		t.Fatal(err)
	}
	if ok, err := s.AddChatToOwnList(ctx, cid, VisibilityOrg, idOfEmail(t, s, reader)); err != nil || !ok {
		t.Fatalf("AddChatToOwnList: ok=%v err=%v", ok, err)
	}
	if unreadFor(t, reader) {
		t.Fatal("re-adding the chat must keep the reader's marker")
	}

	// A later turn raises it again for everyone who has caught up.
	if err := s.MarkAgentTurn(ctx, SourceDashboard, key); err != nil {
		t.Fatalf("MarkAgentTurn second: %v", err)
	}
	if !unreadFor(t, reader) {
		t.Fatal("a new turn must re-raise unread for a caught-up reader")
	}
	// A module's wake makes the chat unread for one reader, unless they read it after the wake.
	if ok, err := s.SetChatRead(ctx, cid, idOfEmail(t, s, reader), true); err != nil || !ok {
		t.Fatalf("SetChatRead(reader) before a wake: ok=%v err=%v", ok, err)
	}
	ownerUnread := unreadFor(t, owner)
	if err := s.MarkUnreadSince(ctx, cid, idOfEmail(t, s, reader), time.Now().Add(-time.Hour)); err != nil || unreadFor(t, reader) {
		t.Fatalf("a wake before the read must keep it read (%v)", err)
	}
	if err := s.MarkUnreadSince(ctx, cid, idOfEmail(t, s, reader), time.Now().Add(time.Second)); err != nil || !unreadFor(t, reader) {
		t.Fatalf("a wake after the read must make it unread (%v)", err)
	}
	if unreadFor(t, owner) != ownerUnread {
		t.Fatal("one reader's wake must not reach another")
	}
	// An unknown chat is a clean miss, and an unknown key a silent no-op.
	if ok, err := s.SetChatRead(ctx, "00000000-0000-0000-0000-000000000000", idOfEmail(t, s, owner), true); err != nil || ok {
		t.Fatalf("SetChatRead unknown chat: ok=%v err=%v (want ok=false)", ok, err)
	}
	if err := s.MarkAgentTurn(ctx, SourceDashboard, "session-does-not-exist"); err != nil {
		t.Fatalf("MarkAgentTurn unknown key must be a no-op: %v", err)
	}
}

// TestChatCompletionLifecycleIntegration walks the conversation's own open/done
// flag against a real Postgres: closing a chat, re-opening it by hand, the
// owner's next turn re-opening it on its own, and the two things that must NOT
// re-open it (an agent reply, a relay). Also pins the gate: the flag is the
// author's, so a recipient of a shared chat can't close it.
func TestChatCompletionLifecycleIntegration(t *testing.T) {
	ctx := context.Background()
	database := dbtest.OpenDB(t)
	s := New(database)

	const owner, reader = "complete-owner@example.com", "complete-reader@example.com"
	uid, err := s.EnsureUser(ctx, owner, "Owner")
	if err != nil {
		t.Fatalf("EnsureUser owner: %v", err)
	}
	if _, err := s.EnsureUser(ctx, reader, "Reader"); err != nil {
		t.Fatalf("EnsureUser reader: %v", err)
	}
	cid, err := s.EnsureChatBySourceKey(ctx, uid, SourceDashboard, "session-complete", "completion test")
	if err != nil {
		t.Fatalf("EnsureChatBySourceKey: %v", err)
	}

	// completed reports the flag as the owner's sidebar feed sees it.
	completed := func(t *testing.T) bool {
		t.Helper()
		chats, err := s.ChatsForUser(ctx, idOfEmail(t, s, owner), 100, 0)
		if err != nil {
			t.Fatalf("ChatsForUser: %v", err)
		}
		for _, c := range chats {
			if c.ID == cid {
				return c.Completed
			}
		}
		t.Fatalf("chat %q missing from the feed", cid)
		return false
	}

	if completed(t) {
		t.Fatal("a fresh chat must start open")
	}
	if ok, err := s.SetChatCompletedForOwner(ctx, cid, idOfEmail(t, s, owner), true); err != nil || !ok {
		t.Fatalf("complete: ok=%v err=%v", ok, err)
	}
	if !completed(t) {
		t.Fatal("completing must close the chat")
	}
	// An agent reply landing after the close leaves it closed — that is what
	// closing it said you were done with — and so does a relay from outside.
	if _, err := s.AppendText(ctx, cid, RoleAssistant, "", "late reply"); err != nil {
		t.Fatalf("AppendText assistant: %v", err)
	}
	if _, err := s.Append(ctx, cid, AppendInput{Role: RoleUser, Text: "PR comment", Origin: OriginVCS, Sender: "octocat"}); err != nil {
		t.Fatalf("Append relay: %v", err)
	}
	if !completed(t) {
		t.Fatal("an agent turn or relay must not re-open a closed chat")
	}
	// The owner typing again does re-open it.
	if _, err := s.AppendText(ctx, cid, RoleUser, uid, "one more thing"); err != nil {
		t.Fatalf("AppendText user: %v", err)
	}
	if completed(t) {
		t.Fatal("the owner's own turn must re-open the chat")
	}
	// Explicit re-open is idempotent on an already-open chat.
	if ok, err := s.SetChatCompletedForOwner(ctx, cid, idOfEmail(t, s, owner), false); err != nil || !ok {
		t.Fatalf("reopen: ok=%v err=%v", ok, err)
	}
	if completed(t) {
		t.Fatal("re-opening an open chat must leave it open")
	}
	// The flag is chat-global and the author's: a recipient can't close it.
	if ok, err := s.ShareChatWith(ctx, cid, idOfEmail(t, s, owner), idOfEmail(t, s, reader), ShareCollaborator); err != nil || !ok {
		t.Fatalf("ShareChatWith: ok=%v err=%v", ok, err)
	}
	if ok, err := s.SetChatCompletedForOwner(ctx, cid, idOfEmail(t, s, reader), true); err != nil || ok {
		t.Fatalf("recipient complete: ok=%v err=%v (want ok=false)", ok, err)
	}
	if completed(t) {
		t.Fatal("a non-author must not be able to close the chat")
	}
	// An unknown chat is a clean miss, not an error.
	if ok, err := s.SetChatCompletedForOwner(ctx, "00000000-0000-0000-0000-000000000000", idOfEmail(t, s, owner), true); err != nil || ok {
		t.Fatalf("unknown chat: ok=%v err=%v (want ok=false)", ok, err)
	}
}

// containsChatID reports whether any summary in the list has the given id.
func containsChatID(chats []ChatSummary, id string) bool {
	for _, c := range chats {
		if c.ID == id {
			return true
		}
	}
	return false
}

// TestMessagePagingIntegration walks a chat's transcript backwards the way the
// dashboard does — tail page first, then one page at a time via the cursor —
// and asserts the window, the ordering, the more-pages flag, and that the pages
// tile the transcript exactly once. Skipped unless POSEIDON_TEST_DATABASE_URL
// is set; see TestChatStoreRoundTripIntegration for the docker one-liner.
func TestMessagePagingIntegration(t *testing.T) {
	ctx := context.Background()
	database := dbtest.OpenDB(t)
	s := New(database)

	uid, err := s.EnsureUser(ctx, "paging@example.com", "Pager")
	if err != nil {
		t.Fatalf("EnsureUser: %v", err)
	}
	cid, err := s.EnsureChatBySourceKey(ctx, uid, SourceDashboard, "session-paging", "paging test")
	if err != nil {
		t.Fatalf("EnsureChatBySourceKey: %v", err)
	}
	const total = 25
	for i := 1; i <= total; i++ {
		if _, err := s.AppendText(ctx, cid, "user", uid, fmt.Sprintf("m%d", i)); err != nil {
			t.Fatalf("AppendText %d: %v", i, err)
		}
	}

	// The tail page is the NEWEST window, chronological, and reports history behind it.
	page, more, err := s.MessagePage(ctx, cid, 0, 10)
	if err != nil {
		t.Fatalf("MessagePage tail: %v", err)
	}
	if len(page) != 10 || !more {
		t.Fatalf("tail page: got %d msgs more=%v, want 10 more=true", len(page), more)
	}
	if page[0].Seq != 16 || page[9].Seq != 25 {
		t.Fatalf("tail page window: got seq %d..%d, want 16..25", page[0].Seq, page[9].Seq)
	}
	if page[0].Text != "m16" || page[9].Text != "m25" {
		t.Fatalf("tail page not chronological: %q..%q", page[0].Text, page[9].Text)
	}
	// The author join is on the paged read too — a shared chat labels its bubbles.
	if page[0].AuthorEmail != "paging@example.com" {
		t.Fatalf("author email on paged read: got %q", page[0].AuthorEmail)
	}

	// Walking back with the cursor tiles the rest, and the last page — shorter
	// than the window because it hit the start — reports no more history.
	seen := map[int64]bool{}
	for _, m := range page {
		seen[m.Seq] = true
	}
	cursor := page[0].Seq
	for more {
		page, more, err = s.MessagePage(ctx, cid, cursor, 10)
		if err != nil {
			t.Fatalf("MessagePage before=%d: %v", cursor, err)
		}
		if len(page) == 0 {
			t.Fatalf("more=true promised a page before seq %d, got none", cursor)
		}
		for _, m := range page {
			if seen[m.Seq] {
				t.Fatalf("seq %d returned by two pages", m.Seq)
			}
			seen[m.Seq] = true
		}
		if last := page[len(page)-1].Seq; last >= cursor {
			t.Fatalf("page before %d leaked seq %d", cursor, last)
		}
		cursor = page[0].Seq
	}
	if len(seen) != total {
		t.Fatalf("paging covered %d of %d messages", len(seen), total)
	}
	if cursor != 1 {
		t.Fatalf("walk ended at seq %d, want the first message", cursor)
	}

	// A window wider than the chat is the whole chat, with nothing behind it.
	all, more, err := s.MessagePage(ctx, cid, 0, 100)
	if err != nil || more || len(all) != total {
		t.Fatalf("oversized window: got %d msgs more=%v err=%v, want %d/false/nil", len(all), more, err, total)
	}
	// A malformed id reads as an empty transcript, matching Messages.
	if msgs, more, err := s.MessagePage(ctx, "not-a-uuid", 0, 10); err != nil || more || msgs != nil {
		t.Fatalf("malformed id: got %v more=%v err=%v, want nil/false/nil", msgs, more, err)
	}

	// MessagesAfter walks forward from a cursor in chronological windows and ends empty.
	var forward []int64
	for after := int64(0); ; {
		got, err := s.MessagesAfter(ctx, cid, after, 10)
		if err != nil {
			t.Fatalf("MessagesAfter after=%d: %v", after, err)
		}
		if len(got) == 0 {
			break
		}
		for _, m := range got {
			forward = append(forward, m.Seq)
		}
		after = got[len(got)-1].Seq
	}
	if len(forward) != total || forward[0] != 1 || forward[total-1] != total || !slices.IsSorted(forward) {
		t.Fatalf("forward walk = %v, want 1..%d", forward, total)
	}
}

// A chat opened on a minted session key takes the id the key encodes.
func TestChatOnMintedSessionKeyIntegration(t *testing.T) {
	ctx := context.Background()
	database := dbtest.OpenDB(t)
	s := New(database)
	uid, err := s.EnsureUser(ctx, "chat-vessel@example.com", "CV")
	if err != nil {
		t.Fatal(err)
	}
	const minted = "5b0e0000-0000-4000-a000-00000000c4a7"
	if id, err := s.EnsureChatOnVessel(ctx, uid, SourceDashboard, "chat-5b0e000000004000a00000000000c4a7", "session-cv", ""); err != nil || id != minted {
		t.Errorf("a chat opened on its minted session key got id %q (err %v), want %q", id, err, minted)
	}
}

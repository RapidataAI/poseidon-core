package chatstore

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/RapidataAI/poseidon-core/gateway/internal/db/dbtest"
	"github.com/RapidataAI/poseidon-core/pkg/blobstore"
)

// A fork shows the conversation up to its cut and nothing a rewind took back: the messages through
// fromSeq that were not rewound, and only the tool calls those turns made. Needs POSEIDON_TEST_DATABASE_URL.
func TestCopyHistoryCutsAtTheForkIntegration(t *testing.T) {
	ctx := context.Background()
	database := dbtest.OpenDB(t)
	s := New(database)
	uid, err := s.EnsureUser(ctx, "fork-cut@example.com", "Fork")
	if err != nil {
		t.Fatal(err)
	}
	t0 := time.Date(2026, 10, 1, 12, 0, 0, 0, time.UTC)
	at := func(min int) time.Time { return t0.Add(time.Duration(min) * time.Minute) }
	type msg struct {
		text    string
		minute  int
		rewound int // the minute it was rewound at; 0 = never
	}
	chat := func(key string, msgs []msg, tools map[string]int) string {
		t.Helper()
		id, err := s.EnsureChatBySourceKey(ctx, uid, SourceDashboard, key, "")
		if err != nil {
			t.Fatal(err)
		}
		for i, m := range msgs {
			role := RoleUser
			if i%2 == 1 {
				role = RoleAssistant
			}
			var rewound *time.Time
			if m.rewound > 0 {
				r := at(m.rewound)
				rewound = &r
			}
			if _, err := database.Pool.Exec(ctx, `INSERT INTO messages (chat_id, seq, role, content, created_at, rewound_at)
				VALUES ($1, $2, $3, jsonb_build_object('text', $4::text), $5, $6)`, id, i+1, role, m.text, at(m.minute), rewound); err != nil {
				t.Fatal(err)
			}
		}
		for tool, minute := range tools {
			if _, err := database.Pool.Exec(ctx, `INSERT INTO chat_tool_events (chat_id, at, tool, verb) VALUES ($1, $2, $3, 'ran')`,
				id, at(minute), tool); err != nil {
				t.Fatal(err)
			}
		}
		return id
	}
	read := func(id string) (texts, tools []string) {
		t.Helper()
		rows, err := database.Pool.Query(ctx, `SELECT content->>'text' FROM messages WHERE chat_id = $1 ORDER BY seq`, id)
		if err != nil {
			t.Fatal(err)
		}
		for rows.Next() {
			var text string
			_ = rows.Scan(&text)
			texts = append(texts, text)
		}
		rows, err = database.Pool.Query(ctx, `SELECT tool FROM chat_tool_events WHERE chat_id = $1 ORDER BY at, id`, id)
		if err != nil {
			t.Fatal(err)
		}
		for rows.Next() {
			var tool string
			_ = rows.Scan(&tool)
			tools = append(tools, tool)
		}
		return texts, tools
	}
	fork := func(from string, through int64, key string) ([]string, []string) {
		t.Helper()
		to, err := s.EnsureChatBySourceKey(ctx, uid, SourceDashboard, key, "")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.CopyHistory(ctx, from, to, through); err != nil {
			t.Fatal(err)
		}
		return read(to)
	}

	turns := chat("chat-fork-cut-src", []msg{{"u1", 0, 0}, {"a1", 2, 0}, {"u2", 3, 0}, {"a2", 5, 0}},
		map[string]int{"turn1": 1, "turn2": 4})
	if texts, tools := fork(turns, 2, "chat-fork-cut-at-2"); !slices.Equal(texts, []string{"u1", "a1"}) || !slices.Equal(tools, []string{"turn1"}) {
		t.Errorf("fork through seq 2 = %v %v, want the first turn and its tool call only", texts, tools)
	}
	if texts, tools := fork(turns, 0, "chat-fork-cut-all"); len(texts) != 4 || len(tools) != 2 {
		t.Errorf("whole fork = %v %v", texts, tools)
	}

	// u2/a2 were rewound at minute 6; u3/a3 came after. The rewound branch's tool calls, one before
	// a2 and one after it but before the rewind, go with it.
	rewound := chat("chat-fork-cut-rewound", []msg{{"u1", 0, 0}, {"a1", 2, 0}, {"u2", 3, 6}, {"a2", 5, 6}, {"u3", 7, 0}, {"a3", 9, 0}},
		map[string]int{"kept": 1, "rewound": 4, "rewound-late": 6, "after": 8})
	if texts, tools := fork(rewound, 0, "chat-fork-cut-rewound-fork"); !slices.Equal(texts, []string{"u1", "a1", "u3", "a3"}) ||
		!slices.Equal(tools, []string{"kept", "after"}) {
		t.Errorf("fork of a rewound chat = %v %v, want nothing from the rewound branch", texts, tools)
	}
}

// A fork shows the images its copied messages carry; a chat naming the same attachment in a
// message it wrote itself does not. Needs POSEIDON_TEST_DATABASE_URL.
func TestChatShowsAttachmentOfCopiedMessageIntegration(t *testing.T) {
	ctx := context.Background()
	database := dbtest.OpenDB(t)
	s := New(database)
	owner, err := s.EnsureUser(ctx, "fork-image@example.com", "Owner")
	if err != nil {
		t.Fatal(err)
	}
	other, err := s.EnsureUser(ctx, "fork-image-other@example.com", "Other")
	if err != nil {
		t.Fatal(err)
	}
	newChat := func(uid, key string) string {
		t.Helper()
		id, err := s.EnsureChatBySourceKey(ctx, uid, SourceDashboard, key, "")
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	source := newChat(owner, "chat-fork-image-src")
	s.Attachments = blobstore.NewMemory()
	att, err := s.SaveAttachment(ctx, owner, "image/png", "image.png", []byte("png"))
	if err != nil {
		t.Fatal(err)
	}
	if err := s.BindAttachments(ctx, source, "", owner, []string{att}); err != nil {
		t.Fatal(err)
	}
	img := []MsgImage{{ID: att, Filename: "image.png", Mime: "image/png"}}
	if _, err := s.Append(ctx, source, AppendInput{Role: RoleUser, AuthorID: owner, Text: "look", Images: img}); err != nil {
		t.Fatal(err)
	}

	fork := newChat(owner, "chat-fork-image-fork")
	if _, err := s.CopyHistory(ctx, source, fork, 0); err != nil {
		t.Fatal(err)
	}
	forged := newChat(other, "chat-fork-image-forged")
	if _, err := s.Append(ctx, forged, AppendInput{Role: RoleUser, AuthorID: other, Text: "look", Images: img}); err != nil {
		t.Fatal(err)
	}

	for name, tc := range map[string]struct {
		chat string
		want bool
	}{
		"fork":   {fork, true},
		"forged": {forged, false},
		"empty":  {newChat(owner, "chat-fork-image-empty"), false},
	} {
		got, err := s.ChatShowsAttachment(ctx, tc.chat, att)
		if err != nil {
			t.Fatal(err)
		}
		if got != tc.want {
			t.Errorf("%s: ChatShowsAttachment = %v, want %v", name, got, tc.want)
		}
	}
}

// An unlisted chat is in no list and no search, yet still resolves by its id. Needs POSEIDON_TEST_DATABASE_URL.
func TestUnlistedChatIsInNoListIntegration(t *testing.T) {
	ctx := context.Background()
	database := dbtest.OpenDB(t)
	s := New(database)
	const email = "unlisted@example.com"
	uid, err := s.EnsureUser(ctx, email, "Unlisted")
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, key := range []string{"session-unlisted-main", "session-unlisted-fork"} {
		id, err := s.EnsureChatBySourceKey(ctx, uid, SourceDashboard, key, "unlistedprobe")
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, id)
	}
	if err := s.SetChatUnlisted(ctx, ids[1], true); err != nil {
		t.Fatal(err)
	}
	listed, err := s.ChatsForUser(ctx, idOfEmail(t, s, email), 50, 0)
	if err != nil {
		t.Fatal(err)
	}
	found, err := s.SearchChats(ctx, idOfEmail(t, s, email), "unlistedprobe", SearchMine, 50)
	if err != nil {
		t.Fatal(err)
	}
	rec, ok, err := s.ChatByRouteID(ctx, ids[1])
	if len(listed) != 1 || listed[0].ID != ids[0] || len(found) != 1 || found[0].ID != ids[0] || err != nil || !ok || !rec.Unlisted {
		t.Fatalf("listed %v, found %v, by id %+v (%v %v): want only the listed chat in lists, the other by id", listed, found, rec, ok, err)
	}
}

// idOfEmail is email's users.id, or an id nobody holds when email never signed in.
func idOfEmail(t *testing.T, s *Store, email string) string {
	t.Helper()
	u, ok, err := Users{Store: s}.Lookup(context.Background(), email)
	id := u.ID
	if err != nil {
		t.Fatal(err)
	}
	if !ok {
		return "00000000-0000-4000-a000-00000000dead"
	}
	return id
}

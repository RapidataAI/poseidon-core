package chatstore

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/RapidataAI/poseidon-core/gateway/internal/db/dbtest"
	"github.com/RapidataAI/poseidon-core/pkg/ids"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
)

// ArchiveQuiet archives only quiet active chats (modules' keepers already left theirs out), and
// Surface brings one back unread. Skipped unless POSEIDON_TEST_DATABASE_URL is set.
func TestArchiveQuietAndSurfaceIntegration(t *testing.T) {
	ctx := context.Background()
	database := dbtest.OpenDB(t)
	s := New(database)
	uid, err := s.EnsureUser(ctx, "retention@example.com", "Retention")
	if err != nil {
		t.Fatal(err)
	}
	chat := func(sql string) string {
		t.Helper()
		id, err := s.EnsureChatBySourceKey(ctx, uid, SourceDashboard, ids.NewChat(time.Now()), "run")
		if err != nil {
			t.Fatal(err)
		}
		if sql != "" {
			if _, err := database.Pool.Exec(ctx, sql, id); err != nil {
				t.Fatalf("%s: %v", sql, err)
			}
		}
		return id
	}
	old := `UPDATE chats SET created_at = now() - interval '2 hours', last_message_at = now() - interval '2 hours' WHERE id = $1`
	quiet, fresh := chat(old), chat("")
	talked := chat(`UPDATE chats SET created_at = now() - interval '2 hours', last_message_at = now() WHERE id = $1`)
	worked := chat(`UPDATE chats SET created_at = now() - interval '2 hours', last_message_at = now() - interval '2 hours',
		last_agent_turn_at = now() WHERE id = $1`)
	atOnce, done := chat(""), chat(`UPDATE chats SET status = 'archived' WHERE id = $1`)

	n, err := s.ArchiveQuiet(ctx, map[string]time.Duration{
		quiet: time.Hour, fresh: time.Hour, talked: time.Hour, worked: time.Hour,
		atOnce: 0, done: 0, "not-a-uuid": 0,
	})
	if err != nil || n != 2 {
		t.Fatalf("ArchiveQuiet = %d, %v; want the quiet chat and the one archived at once", n, err)
	}
	for id, want := range map[string]string{quiet: StatusArchived, atOnce: StatusArchived, fresh: StatusActive,
		talked: StatusActive, worked: StatusActive, done: StatusArchived} {
		var got string
		if err := database.Pool.QueryRow(ctx, `SELECT status FROM chats WHERE id = $1`, id).Scan(&got); err != nil || got != want {
			t.Errorf("chat %s is %q (%v), want %q", id, got, err, want)
		}
	}
	if n, err := s.ArchiveQuiet(ctx, nil); n != 0 || err != nil {
		t.Fatalf("ArchiveQuiet(nil) = %d, %v", n, err)
	}

	if err := s.Surface(ctx, quiet); err != nil {
		t.Fatal(err)
	}
	var status string
	var turn *time.Time
	if err := database.Pool.QueryRow(ctx, `SELECT status, last_agent_turn_at FROM chats WHERE id = $1`, quiet).
		Scan(&status, &turn); err != nil || status != StatusActive || turn == nil || time.Since(*turn) > time.Minute {
		t.Fatalf("surfaced chat = %q, %v (%v)", status, turn, err)
	}
	for _, id := range []string{"00000000-0000-4000-8000-000000000000", "nope"} {
		if err := s.Surface(ctx, id); !errors.Is(err, moduleapi.ErrNoChat) {
			t.Fatalf("Surface(%s) = %v, want ErrNoChat", id, err)
		}
	}

	users := Users{Store: s}
	got, err := users.ByID(ctx, []string{uid, "00000000-0000-4000-8000-000000000000", "nope"})
	if err != nil || len(got) != 1 || got[uid].Email != "retention@example.com" || got[uid].Name != "Retention" {
		t.Fatalf("ByID = %+v, %v", got, err)
	}
}

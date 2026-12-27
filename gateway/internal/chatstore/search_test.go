package chatstore

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/RapidataAI/poseidon-core/gateway/internal/db/dbtest"
	"github.com/RapidataAI/poseidon-core/pkg/ids"
)

func TestEscapeLike(t *testing.T) {
	cases := []struct {
		in, want string
	}{
		{"japanese", "japanese"},
		{"100%", `100\%`},
		{"snake_case", `snake\_case`},
		{`back\slash`, `back\\slash`},
	}
	for _, tc := range cases {
		if got := escapeLike(tc.in); got != tc.want {
			t.Errorf("escapeLike(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

// TestSearchChatsIntegration is the point of the feature: a chat is findable by
// something said in the middle of it, and by a teammate who does not own it.
// Skipped unless POSEIDON_TEST_DATABASE_URL is set — see TestChatStoreRoundTripIntegration
// for the docker one-liner.
func TestSearchChatsIntegration(t *testing.T) {
	ctx := context.Background()
	database := dbtest.OpenDB(t)
	s := New(database)

	owner, err := s.EnsureUser(ctx, "mads-search@example.com", "Mads")
	if err != nil {
		t.Fatalf("EnsureUser owner: %v", err)
	}
	// The reader must exist as a user row: SearchChats resolves the caller's id
	// to decide which hits are theirs.
	if _, err := s.EnsureUser(ctx, "jordan-search@example.com", "Jordan"); err != nil {
		t.Fatalf("EnsureUser reader: %v", err)
	}

	chat, err := s.EnsureChatBySourceKey(ctx, owner, SourceDashboard, ids.NewChat(time.Now()), "session-search-test")
	if err != nil {
		t.Fatalf("EnsureChatBySourceKey: %v", err)
	}
	if err := s.SetTitle(ctx, chat, "Export job question translations"); err != nil {
		t.Fatalf("SetTitle: %v", err)
	}
	if _, err := s.AppendText(ctx, chat, RoleUser, owner, "the first message, which mentions nothing special"); err != nil {
		t.Fatalf("AppendText opener: %v", err)
	}
	if _, err := s.AppendText(ctx, chat, RoleAssistant, "", "The Japanese katakana came back wrong for that order because the cache key is case-sensitive."); err != nil {
		t.Fatalf("AppendText body: %v", err)
	}

	// The match is mid-transcript and in a chat the reader does not own — the two
	// things the old title-only, owner-scoped filter could not reach.
	hits, err := s.SearchChats(ctx, idOfEmail(t, s, "jordan-search@example.com"), "japanese katakana", SearchAll, 0)
	if err != nil {
		t.Fatalf("SearchChats: %v", err)
	}
	hit := findHit(hits, chat)
	if hit == nil {
		t.Fatalf("search missed the chat; got %d hits", len(hits))
	}
	if hit.Mine {
		t.Error("a chat the caller does not own must not be marked mine")
	}
	if hit.OwnerEmail != "mads-search@example.com" {
		t.Errorf("OwnerEmail = %q, want the author's", hit.OwnerEmail)
	}
	if !strings.Contains(hit.Snippet, "<<") {
		t.Errorf("Snippet = %q, want the matched terms delimited", hit.Snippet)
	}

	assertScopedOut(t, s, chat)
	if team, err := s.SearchChats(ctx, idOfEmail(t, s, "jordan-search@example.com"), "japanese katakana", SearchTeam, 0); err != nil || findHit(team, chat) != nil {
		t.Errorf("team scope reached a chat jordan may not open: %v", err)
	}

	// The author's own chat sorts as theirs.
	own, err := s.SearchChats(ctx, idOfEmail(t, s, "mads-search@example.com"), "katakana", SearchMine, 0)
	if err != nil {
		t.Fatalf("SearchChats as owner: %v", err)
	}
	if h := findHit(own, chat); h == nil || !h.Mine {
		t.Errorf("owner's own chat should come back with mine=true, got %+v", h)
	}

	// A title-only match still lands, with no snippet to show for it.
	byTitle, err := s.SearchChats(ctx, idOfEmail(t, s, "jordan-search@example.com"), "Export job question", SearchAll, 0)
	if err != nil {
		t.Fatalf("SearchChats by title: %v", err)
	}
	if findHit(byTitle, chat) == nil {
		t.Error("a title match should still be found")
	}

	// A blank query is the empty result, not every chat in the deployment.
	if hits, err := s.SearchChats(ctx, idOfEmail(t, s, "jordan-search@example.com"), "   ", SearchAll, 0); err != nil || len(hits) != 0 {
		t.Errorf("blank query: got %d hits, err=%v", len(hits), err)
	}
}

// The default scope must not reach a teammate's chat: widening is the caller's
// explicit choice, and a search box that silently returned everyone's chats
// would be a different product.
func assertScopedOut(t *testing.T, s *Store, chat string) {
	t.Helper()
	hits, err := s.SearchChats(context.Background(), idOfEmail(t, s, "jordan-search@example.com"), "japanese katakana", SearchMine, 0)
	if err != nil {
		t.Fatalf("SearchChats own-scope: %v", err)
	}
	if findHit(hits, chat) != nil {
		t.Error("own-scope search returned a chat the caller neither owns nor was shared")
	}
}

func findHit(hits []SearchResult, id string) *SearchResult {
	for i := range hits {
		if hits[i].ID == id {
			return &hits[i]
		}
	}
	return nil
}

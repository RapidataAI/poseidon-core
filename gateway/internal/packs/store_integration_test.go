package packs

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/RapidataAI/poseidon-core/gateway/internal/db"
	"github.com/RapidataAI/poseidon-core/gateway/internal/db/dbtest"
)

// testUser is email's users.id, creating the row on first use.
func testUser(t *testing.T, database *db.DB, email string) string {
	t.Helper()
	var id string
	err := database.Pool.QueryRow(context.Background(), `INSERT INTO users (email, display_name) VALUES ($1, $1)
		ON CONFLICT (email) DO UPDATE SET email = EXCLUDED.email RETURNING id::text`, email).Scan(&id)
	if err != nil {
		t.Fatal(err)
	}
	return id
}

// TestStoreIntegration runs admin, settings and resolve against a real
// Postgres. Skipped unless POSEIDON_TEST_DATABASE_URL is set.
func TestStoreIntegration(t *testing.T) {
	ctx := context.Background()
	database := dbtest.OpenDB(t)
	const member, plain = "packs-it-member@example.com", "packs-it-plain@example.com"
	clean := func() {
		_, _ = database.Pool.Exec(ctx, "DELETE FROM users WHERE email IN ($1, $2)", member, plain)
	}
	clean()
	t.Cleanup(clean)
	s := NewStore(database)
	r := &Resolver{Store: s, Org: "example", Enabled: true}
	memberID := testUser(t, database, member)
	if _, err := database.Pool.Exec(ctx, "INSERT INTO users (email, display_name) VALUES ($1, 'Plain User')", plain); err != nil {
		t.Fatal(err)
	}

	// Settings are pinned with the packs.
	if err := s.SaveSettings(ctx, memberID, Settings{OutputStyle: "../etc"}); !errors.Is(err, ErrInvalidProfile) {
		t.Errorf("unknown style: %v", err)
	}
	if err := s.SaveSettings(ctx, memberID, Settings{NotifyTerminal: true}); err != nil {
		t.Fatal(err)
	}
	if st, err := s.Settings(ctx, memberID); err != nil || !st.NotifyTerminal || st.OutputStyle != "" {
		t.Errorf("settings = %+v, %v", st, err)
	}
	if snap := r.ResolveOrUnpinned(ctx, memberID); snap.Settings == nil || !snap.Settings.NotifyTerminal {
		t.Errorf("pinned settings = %+v", snap.Settings)
	}
	if got := names(r.ResolveOrUnpinned(ctx, "8f1d1c7a-0b5e-4f2a-9a8e-0c3b1d2e4f51")); !slices.Equal(got, []string{"org/example"}) {
		t.Errorf("a stranger resolves to %v, want the org alone", got)
	}
}

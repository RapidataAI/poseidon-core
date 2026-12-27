package productitems

import (
	"context"
	"testing"

	"github.com/RapidataAI/poseidon-core/gateway/internal/db"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
)

// Rows follow CRs: a hosted vessel has one, a deleted or missed one is gone, a reused name
// comes back, and an unapplied spawn is never swept.
func TestHostedVesselsIntegration(t *testing.T) {
	database := openHooksDB(t)
	ctx := context.Background()
	s := New(database)
	run := uuid.NewString()[:8]
	owner, err := s.ensureUser(ctx, "hosted-"+run+"@example.com", "Hosted")
	if err != nil {
		t.Fatal(err)
	}
	reused, missed, chatOnly, pending, deleted := "t-reused-"+run, "session-missed-"+run,
		"session-chat-"+run, "session-pending-"+run, "session-deleted-"+run
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := database.Pool.Exec(ctx, sql, args...); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}

	must(s.HostVessel(ctx, reused, db.FormatUUID(owner)))
	exec(`INSERT INTO vessels (name, owner_id) VALUES ($1, $2)`, missed, owner)
	exec(`INSERT INTO vessels (name, owner_id, spawn_spec) VALUES ($1, $2, '{}')`, pending, owner)
	for _, v := range []string{chatOnly, deleted} {
		exec(`INSERT INTO chats (author_id, source, vessel) VALUES ($1, 'dashboard', $2)`, owner, v)
	}
	must(s.MarkVesselGone(ctx, reused))
	must(s.HostVessel(ctx, reused, db.FormatUUID(owner)))
	must(s.MarkVesselGone(ctx, deleted))
	_, err = s.SweepGoneVessels(ctx, []string{reused})
	must(err)

	for _, tc := range []struct {
		vessel string
		gone   bool
	}{
		{reused, false},
		{missed, true},
		{pending, false},
		{chatOnly, true},
		{deleted, true},
	} {
		var ownerID pgtype.UUID
		var gone bool
		if err := database.Pool.QueryRow(ctx, `SELECT owner_id, gone_at IS NOT NULL FROM vessels WHERE name = $1`,
			tc.vessel).Scan(&ownerID, &gone); err != nil {
			t.Fatalf("%s: %v", tc.vessel, err)
		}
		if gone != tc.gone || ownerID != owner {
			t.Errorf("%s: gone=%v owner=%v, want gone=%v owner=%v", tc.vessel, gone, ownerID, tc.gone, owner)
		}
	}
	got, err := s.GoneVessels(ctx, []string{reused, deleted, chatOnly})
	must(err)
	if len(got) != 2 || !got[deleted] || !got[chatOnly] {
		t.Fatalf("GoneVessels = %v, want %s and %s", got, deleted, chatOnly)
	}
}

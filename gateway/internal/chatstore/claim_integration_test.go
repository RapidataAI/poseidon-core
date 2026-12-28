package chatstore

import (
	"context"
	"testing"

	"github.com/RapidataAI/poseidon-core/gateway/internal/db/dbtest"
)

// Replicas opening one channel chat race to claim its vessel: the first claim wins, a chat whose
// vessel is gone moves once, and a writer still holding the old name loses.
func TestClaimChatVesselIntegration(t *testing.T) {
	ctx := context.Background()
	database := dbtest.OpenDB(t)
	s := New(database)
	authorID, err := s.EnsureUser(ctx, "claim@example.com", "Owner")
	if err != nil {
		t.Fatal(err)
	}
	chatID, err := s.EnsureChatBySourceKey(ctx, authorID, "slack", "C-CLAIM|1", "")
	if err != nil {
		t.Fatal(err)
	}
	for _, step := range []struct{ old, claim, want string }{
		{"", "session-claim", "session-claim"},
		{"", "session-late", "session-claim"},
		{"session-claim", "ves-14xv70axsample", "ves-14xv70axsample"},
		{"session-claim", "ves-14xv70axgn5ctj", "ves-14xv70axsample"},
	} {
		if got, err := s.ClaimChatVessel(ctx, chatID, step.old, step.claim); err != nil || got != step.want {
			t.Fatalf("claim %q over %q = %q, %v; want %q", step.claim, step.old, got, err, step.want)
		}
	}
}

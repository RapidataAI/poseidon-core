package chatstore

import (
	"context"
	"testing"
	"time"

	"github.com/RapidataAI/poseidon-core/gateway/internal/db/dbtest"
	"github.com/RapidataAI/poseidon-core/pkg/ids"
)

func TestContextBaselineIntegration(t *testing.T) {
	ctx := context.Background()
	database := dbtest.OpenDB(t)
	s := New(database)

	uid, err := s.EnsureUser(ctx, "baseline@example.com", "Baseline")
	if err != nil {
		t.Fatalf("EnsureUser: %v", err)
	}
	cid, err := s.EnsureChatBySourceKey(ctx, uid, SourceDashboard, ids.NewChat(time.Now()), "")
	if err != nil {
		t.Fatalf("EnsureChatBySourceKey: %v", err)
	}
	turn := func(cacheRead int64) {
		t.Helper()
		u := &MsgUsage{Input: 10, Output: 99, CacheRead: cacheRead, CacheCreation: 5}
		if _, err := s.Append(ctx, cid, AppendInput{Role: RoleAssistant, Text: "reply", Usage: u}); err != nil {
			t.Fatalf("append metered turn: %v", err)
		}
	}
	want := func(tokens int64, ok bool) {
		t.Helper()
		got, gotOK, err := s.ContextBaseline(ctx, cid)
		if err != nil || got != tokens || gotOK != ok {
			t.Fatalf("ContextBaseline = %d, %v, %v; want %d, %v", got, gotOK, err, tokens, ok)
		}
	}

	want(0, false)
	if _, err := s.AppendText(ctx, cid, RoleUser, uid, "hello"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AppendText(ctx, cid, RoleAssistant, "", "an unmetered turn"); err != nil {
		t.Fatal(err)
	}
	want(0, false)

	turn(40_000)
	turn(90_000)
	want(40_015, true)

	if _, err := s.AppendText(ctx, cid, RoleSystem, "", CompactionNotePrefix+" on request (90k tokens summarized)."); err != nil {
		t.Fatal(err)
	}
	want(0, false)
	turn(12_000)
	turn(30_000)
	want(12_015, true)

	if _, err := s.AppendText(ctx, cid, RoleSystem, "", "Model changed to pane-large"); err != nil {
		t.Fatal(err)
	}
	want(12_015, true)
}

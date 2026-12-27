package chatstore

import (
	"context"
	"testing"

	"github.com/RapidataAI/poseidon-core/gateway/internal/db/dbtest"
	"github.com/RapidataAI/poseidon-core/gateway/internal/tooluse"
)

// A chat's tool log reads back in order from the last id held, plan included, and a step's detail
// only when asked for. Needs POSEIDON_TEST_DATABASE_URL.
func TestToolEventsIntegration(t *testing.T) {
	ctx := context.Background()
	database := dbtest.OpenDB(t)
	s := New(database)
	uid, err := s.EnsureUser(ctx, "tools@example.com", "Tools")
	if err != nil {
		t.Fatal(err)
	}
	chatID, err := s.EnsureChatBySourceKey(ctx, uid, SourceDashboard, "session-tools-it", "")
	if err != nil {
		t.Fatal(err)
	}

	first, err := s.RecordToolEvent(ctx, chatID, "Read", tooluse.Step{Verb: "Read", Target: "checkout/config.go", Result: "212 lines", DurationMs: 42})
	if err != nil {
		t.Fatalf("RecordToolEvent: %v", err)
	}
	plan := []tooluse.PlanItem{{Text: "Raise the cap", Status: "in_progress"}}
	if _, err := s.RecordToolEvent(ctx, chatID, "TodoWrite", tooluse.Step{Verb: "Plan", Plan: plan}); err != nil {
		t.Fatalf("RecordToolEvent (plan): %v", err)
	}
	diff := &tooluse.Detail{Input: "file_path: checkout/config.go", Diff: []string{"-a", "+b"}}
	edit, err := s.RecordToolEvent(ctx, chatID, "Edit", tooluse.Step{Verb: "Edit", Additions: 3, Deletions: 1, Outcome: tooluse.OK, Detail: diff})
	if err != nil || !edit.HasDetail {
		t.Fatalf("RecordToolEvent (edit) = %+v, %v", edit, err)
	}

	all, err := s.ToolEvents(ctx, chatID, 0, 0)
	if err != nil {
		t.Fatalf("ToolEvents: %v", err)
	}
	if len(all) != 3 || all[0].ID != first.ID || all[0].Result != "212 lines" || all[0].At.IsZero() || all[0].DurationMs != 42 || all[1].DurationMs != 0 {
		t.Fatalf("all = %+v", all)
	}
	if len(all[1].Plan) != 1 || all[1].Plan[0] != plan[0] {
		t.Fatalf("plan = %+v", all[1].Plan)
	}
	if all[2].Additions != 3 || all[2].Deletions != 1 || all[2].Outcome != "ok" || !all[2].HasDetail || all[0].HasDetail {
		t.Fatalf("edit = %+v", all[2])
	}
	got, err := s.ToolEventDetail(ctx, chatID, edit.ID)
	if err != nil || got == nil || got.Input != diff.Input || len(got.Diff) != 2 || got.Diff[1] != "+b" {
		t.Fatalf("ToolEventDetail = %+v, %v", got, err)
	}
	if none, err := s.ToolEventDetail(ctx, chatID, first.ID); none != nil || err != nil {
		t.Fatalf("a step with no detail = %+v, %v", none, err)
	}
	other, err := s.EnsureChatBySourceKey(ctx, uid, SourceDashboard, "session-tools-it-other", "")
	if err != nil {
		t.Fatal(err)
	}
	if leaked, err := s.ToolEventDetail(ctx, other, edit.ID); leaked != nil || err != nil {
		t.Fatalf("another chat reads this one's step: %+v, %v", leaked, err)
	}
	after, err := s.ToolEvents(ctx, chatID, all[1].ID, 10)
	if err != nil || len(after) != 1 || after[0].Verb != "Edit" {
		t.Fatalf("after %d = %+v (%v)", all[1].ID, after, err)
	}
	binary := tooluse.Step{Verb: "Read", Target: "a.bin", Detail: &tooluse.Detail{Output: "PK\x03\x04\x00\x00"}}
	if _, err := s.RecordToolEvent(ctx, other, "Read", binary); err != nil {
		t.Fatalf("RecordToolEvent (NUL bytes): %v", err)
	}
	described := tooluse.Step{Verb: "Run", Target: "go test ./checkout/...", Summary: "Run the checkout tests"}
	if _, err := s.RecordToolEvent(ctx, other, "Bash", described); err != nil {
		t.Fatalf("RecordToolEvent (described): %v", err)
	}
	if back, err := s.ToolEvents(ctx, other, 0, 0); err != nil || len(back) == 0 || back[len(back)-1].Summary != described.Summary {
		t.Fatalf("a described command reads back as %+v (%v)", back, err)
	}
}

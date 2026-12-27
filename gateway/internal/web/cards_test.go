package web

import (
	"testing"
	"time"

	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
)

// A record with no vessel and status todo is a draft card keyed by its item; one whose
// vessel was reaped keeps the vessel's name and is no draft.
func TestRecordRowMarksDrafts(t *testing.T) {
	created := time.Date(2026, 6, 23, 12, 0, 0, 0, time.UTC)
	draft := recordRow(&moduleapi.RecordCard{ItemID: "item-123", Title: "Jot an idea", Brief: "the brief",
		Status: "todo", Owner: moduleapi.Person{Email: "carol@example.com", Name: "Carol"}, CreatedAt: created}, false).resp
	if !draft.Draft || draft.ItemID != "item-123" || draft.Name != "" || draft.WorkState != "todo" ||
		draft.Summary != "Jot an idea" || draft.Prompt != "the brief" || draft.OwnerName != "Carol" {
		t.Fatalf("draft card = %+v", draft)
	}
	hist := recordRow(&moduleapi.RecordCard{ItemID: "item-456", Title: "Old work", Status: "done",
		VesselName: "session-old", CreatedAt: created}, false).resp
	if hist.Draft || hist.ItemID != "" || hist.Name != "session-old" {
		t.Fatalf("historical card = %+v", hist)
	}
	if withID := recordRow(&moduleapi.RecordCard{ItemID: "item-456", VesselName: "session-old"}, true).resp; withID.ItemID != "item-456" {
		t.Fatalf("RecordItemIDs card = %+v", withID)
	}
}

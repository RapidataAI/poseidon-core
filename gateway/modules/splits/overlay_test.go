package splits

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
)

// The session keys, the Inbox section and core's lineage read the split tables: a pending
// split only where the work record renders, its budget on a session's own card, the latest
// decision of tracked work, and a child's parent and root.
func TestReads(t *testing.T) {
	ctx := context.Background()
	s := newSplitsTest(t)
	s.track("root")
	s.place("root", "mid")
	s.place("mid", "leaf")
	s.propose("leaf", Subtask{Goal: "one"}, Subtask{Goal: "two", Model: "claude-opus-5-5"})

	overlays := s.host.SessionOverlays()
	if len(overlays) != 2 || overlays[0].Keys[0] != keyProposal || !overlays[0].Pending || overlays[1].Pending {
		t.Fatalf("overlays = %+v", overlays)
	}
	rows := []moduleapi.OverlayRow{
		{Vessel: s.name("leaf"), Work: true, Card: true},
		{Vessel: s.name("leaf"), Work: true},
		{Vessel: s.name("leaf")},
		{Vessel: s.name("root"), Work: true},
	}
	got, err := overlays[0].Read(ctx, moduleapi.Viewer{}, rows)
	if err != nil {
		t.Fatal(err)
	}
	card, _ := json.Marshal(got[0][keyProposal])
	list, _ := json.Marshal(got[1][keyProposal])
	if want := `"autoBudget":{"used":0,"limit":5}`; !strings.Contains(string(card), want) || strings.Contains(string(list), "autoBudget") ||
		got[2] != nil || got[3] != nil {
		t.Fatalf("proposal rows = %s | %s | %v | %v", card, list, got[2], got[3])
	}
	if ask := overlays[0].Asks(keyProposal, card); ask != "Approve splitting this into 2 child vessels" {
		t.Fatalf("ask = %q", ask)
	}

	splits, err := overlays[1].Read(ctx, moduleapi.Viewer{}, []moduleapi.OverlayRow{{Vessel: s.name("root"), Work: true}})
	if err != nil || splits[0] == nil || splits[0][keySplit].(splitJSON).Status != "approved" {
		t.Fatalf("root's split = %+v, %v", splits, err)
	}

	items := s.host.InboxItems(ctx, "approvals", moduleapi.InboxRequest{Owner: owner,
		Vessels: []moduleapi.InboxVessel{{Name: s.name("leaf"), OwnerID: owner, Title: "Leaf"}, {Name: s.name("root"), OwnerID: owner}}})
	if len(items) != 1 || items[0].Vessel != s.name("leaf") || items[0].Reason != "decomposition awaiting approval" {
		t.Fatalf("approvals = %+v", items)
	}

	lin, err := s.host.Lineages()[0](ctx, []string{s.name("leaf"), s.name("mid"), s.name("root")})
	if err != nil || lin[s.name("leaf")] != (moduleapi.Lineage{Parent: s.name("mid"), Feature: s.name("root")}) ||
		lin[s.name("mid")] != (moduleapi.Lineage{Parent: s.name("root"), Feature: s.name("root")}) {
		t.Fatalf("lineage = %+v, %v", lin, err)
	}
	if _, ok := lin[s.name("root")]; ok {
		t.Fatalf("a root has a lineage: %+v", lin)
	}
}

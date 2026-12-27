package productitems

import (
	"context"
	"reflect"
	"testing"

	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
)

// The work record of each vessel: work-state and PRs, nothing for a vessel never mirrored.
func TestWorkRecordIntegration(t *testing.T) {
	ctx := context.Background()
	s := New(openHooksDB(t))

	const ranked, owner = "session-workrecord-ranked", "workrecord-alice@example.com"
	if _, err := s.Track(ctx, TrackInput{VesselName: ranked, Owner: person(t, s, owner, "Alice"), Title: ranked}); err != nil {
		t.Fatalf("Track: %v", err)
	}
	if err := s.SetPRsByVessel(ctx, ranked, []PR{{Repo: "example-org/poseidon", Number: 3, State: "open", Draft: true}}); err != nil {
		t.Fatalf("SetPRsByVessel: %v", err)
	}
	work, err := s.WorkRecordByVessels(ctx, []string{ranked, "session-workrecord-never-mirrored"})
	if err != nil {
		t.Fatalf("WorkRecordByVessels: %v", err)
	}
	if w := work[ranked]; w.CardID == "" || w.WorkState != defaultStatus || len(w.PRs) != 1 || !w.PRs[0].Draft {
		t.Fatalf("work record of the ranked card = %+v", w)
	}
	if _, ok := work["session-workrecord-never-mirrored"]; ok {
		t.Fatalf("an un-mirrored vessel has a work record")
	}
	if one, err := s.WorkRecordByVessel(ctx, ranked); err != nil || !reflect.DeepEqual(one, work[ranked]) {
		t.Fatalf("WorkRecordByVessel = %+v, %v", one, err)
	}
}

// MoveWorkState runs the change hooks once per real move, never for a conversation or a repeat.
func TestMoveWorkStateNotifiesOnlyMoves(t *testing.T) {
	ctx := context.Background()
	s := New(openHooksDB(t))
	var seen []moduleapi.WorkChange
	s.WorkHooks().AddChangeHook("splits", func(_ context.Context, c moduleapi.WorkChange) { seen = append(seen, c) })
	s.WorkHooks().AddChangeHook("broken", func(context.Context, moduleapi.WorkChange) { panic("boom") })

	const tracked, convo = "session-move-tracked", "session-move-convo"
	if _, err := s.Track(ctx, TrackInput{VesselName: tracked, Owner: person(t, s, "move@example.com", ""), Title: tracked}); err != nil {
		t.Fatal(err)
	}
	for _, step := range []struct {
		vessel, to string
		derived    bool
	}{{tracked, "done", false}, {tracked, "done", false}, {tracked, "building", true}, {convo, "done", false}} {
		if _, err := s.MoveWorkState(ctx, step.vessel, step.to, step.derived); err != nil {
			t.Fatalf("MoveWorkState(%s, %s) = %v", step.vessel, step.to, err)
		}
	}
	want := []moduleapi.WorkChange{
		{Vessel: tracked, From: defaultStatus, To: "done"},
		{Vessel: tracked, From: "done", To: "building", Derived: true},
	}
	if !reflect.DeepEqual(seen, want) {
		t.Fatalf("changes = %+v, want %+v", seen, want)
	}
}

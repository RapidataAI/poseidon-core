package chatstate

import (
	"testing"
	"time"
)

func TestDerive(t *testing.T) {
	now := time.Date(2026, 10, 27, 12, 0, 0, 0, time.UTC)
	ago := func(d time.Duration) time.Time { return now.Add(-d) }
	running := Input{Phase: "Running", Activity: "busy", ActiveAt: ago(time.Minute)}
	pr := func(state string) PR { return PR{Repo: "example-org/example-worker", Number: 425, State: state} }
	for _, tc := range []struct {
		name   string
		in     Input
		want   State
		reason string
		who    string
	}{
		{"nothing", Input{}, Open, "", ""},
		{"ask outranks done", Input{Asks: "Which DB?", Completed: true}, You, "Which DB?", ""},
		{"ask outranks an open PR", Input{Asks: "Raise checkout to 16 pods?", PRs: []PR{pr("open")}}, You, "Raise checkout to 16 pods?", ""},
		{"child ask lifts parent", Input{ChildAsks: "Which DB?"}, You, "Fleet: Which DB?", ""},
		{"turn running", running, Working, "", ""},
		{"stale turn", Input{Phase: "Running", Activity: "busy", ActiveAt: ago(time.Hour)}, Open, "", ""},
		{"workflow after the turn", Input{Phase: "Running", Activity: "idle", Background: true, ActiveAt: ago(time.Minute)}, Working, "", ""},
		{"stale workflow", Input{Phase: "Running", Activity: "idle", Background: true, ActiveAt: ago(time.Hour)}, Open, "", ""},
		{"child turn", Input{ChildWorking: true, Completed: true}, Working, "", ""},
		{"done", Input{Completed: true, Phase: "Failed"}, Done, "", ""},
		{"failed", Input{Phase: "Failed"}, You, "Vessel failed", ""},
		{"dead end", Input{PRs: []PR{pr("closed"), pr("closed")}}, You, "Every PR closed unmerged", ""},
		{"cleared dead end", Input{PRs: []PR{pr("closed")}, BlockCleared: true}, Open, "", ""},
		{"cleared failure", Input{Phase: "Failed", BlockCleared: true}, Open, "", ""},
		{"held write", Input{HeldWrite: true}, You, "A write waits for your approval", ""},
		{"held write outranks a turn and done", Input{HeldWrite: true, Completed: true, Phase: "Running", Activity: "busy"}, You, "A write waits for your approval", ""},
		{"open PR waits on review", Input{PRs: []PR{pr("closed"), pr("open")}}, Waiting, "", "example-worker#425"},
		{"open PR awaiting your review needs you", Input{PRs: []PR{{Repo: "example-org/example-worker", Number: 425, State: "open", ReviewByYou: true}}}, You, "Review example-worker#425", ""},
		{"your review outranks another open PR", Input{PRs: []PR{pr("open"), {Repo: "example-org/poseidon", Number: 7, State: "open", ReviewByYou: true}}}, You, "Review poseidon#7", ""},
		{"PR you can review or merge yourself stays open", Input{PRs: []PR{{Repo: "example-org/poseidon", Number: 7, State: "open", CanActSelf: true}}}, Open, "", ""},
		{"explicit review request outranks self-actionable", Input{PRs: []PR{{Repo: "example-org/poseidon", Number: 7, State: "open", ReviewByYou: true, CanActSelf: true}}}, You, "Review poseidon#7", ""},
		{"self-actionable PR alongside another open PR waits only on the other", Input{PRs: []PR{pr("open"), {Repo: "example-org/poseidon", Number: 7, State: "open", CanActSelf: true}}}, Waiting, "", "example-worker#425"},
		{"draft PR awaiting your review stays open", Input{PRs: []PR{{Repo: "example-org/poseidon", Number: 7, State: "open", Draft: true, ReviewByYou: true}}}, Open, "", ""},
		{"merged PR awaiting your review stays open", Input{PRs: []PR{{Repo: "example-org/poseidon", Number: 7, State: "merged", ReviewByYou: true}}}, Open, "", ""},
		{"done outranks your review", Input{Completed: true, PRs: []PR{{Repo: "example-org/poseidon", Number: 7, State: "open", ReviewByYou: true}}}, Done, "", ""},
		{"working outranks your review", Input{Phase: "Running", Activity: "busy", ActiveAt: ago(time.Minute), PRs: []PR{{Repo: "example-org/poseidon", Number: 7, State: "open", ReviewByYou: true}}}, Working, "", ""},
		{"changes requested on your PR needs you", Input{PRs: []PR{pr("open"), {Repo: "example-org/poseidon", Number: 7, State: "open", ChangesRequested: true}}}, You, "Changes requested on poseidon#7", ""},
		{"working outranks changes requested", Input{Phase: "Running", Activity: "busy", ActiveAt: ago(time.Minute), PRs: []PR{{Repo: "example-org/poseidon", Number: 7, State: "open", ChangesRequested: true}}}, Working, "", ""},
		{"child turn outranks changes requested", Input{ChildWorking: true, PRs: []PR{{Repo: "example-org/poseidon", Number: 7, State: "open", ChangesRequested: true}}}, Working, "", ""},
		{"done outranks changes requested", Input{Completed: true, PRs: []PR{{Repo: "example-org/poseidon", Number: 7, State: "open", ChangesRequested: true}}}, Done, "", ""},
		{"merged PR with changes requested stays open", Input{PRs: []PR{{Repo: "example-org/poseidon", Number: 7, State: "merged", ChangesRequested: true}}}, Open, "", ""},
		{"unconfirmed PR counts as open", Input{PRs: []PR{{Repo: "example-org/poseidon", State: ""}}}, Waiting, "", "poseidon"},
		{"merged PR alone", Input{PRs: []PR{pr("merged")}}, Open, "", ""},
		{"draft is the owner's move", Input{PRs: []PR{{Repo: "example-org/poseidon", Number: 1, State: "open", Draft: true}}}, Open, "", ""},
	} {
		got := Derive(tc.in, now)
		if got.State != tc.want || got.Reason != tc.reason || (got.State == Waiting) != (got.Wait != nil) ||
			(got.Wait != nil && got.Wait.Who != tc.who) {
			t.Errorf("%s: got %+v, want %s %q", tc.name, got, tc.want, tc.reason)
		}
	}
}

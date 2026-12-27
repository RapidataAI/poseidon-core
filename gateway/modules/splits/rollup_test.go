package splits

import (
	"context"
	"strings"
	"testing"

	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi/moduletest"
)

// A child's change refolds its conductor from its children, and only a child's own move into
// done wakes it to report up; a conductor still deciding its own split keeps its state.
func TestRollUp(t *testing.T) {
	for _, tc := range []struct {
		name       string
		otherState string
		change     moduleapi.WorkChange
		pending    bool
		folded     string
		toldReport bool
	}{
		{name: "the last child done", otherState: "done", change: moduleapi.WorkChange{From: "review", To: "done"},
			folded: "done", toldReport: true},
		{name: "a sibling still building", otherState: "building", change: moduleapi.WorkChange{From: "review", To: "done"},
			folded: "building", toldReport: true},
		{name: "a derived done wakes nobody", otherState: "done", change: moduleapi.WorkChange{From: "building", To: "done", Derived: true},
			folded: "done"},
		{name: "a pending split keeps the conductor", otherState: "done", change: moduleapi.WorkChange{From: "review", To: "done"},
			pending: true, toldReport: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newSplitsTest(t)
			s.track("conductor")
			s.place("conductor", "a")
			s.place("conductor", "b")
			moduletest.SetWorkState(t, s.pool, s.name("a"), "done")
			moduletest.SetWorkState(t, s.pool, s.name("b"), tc.otherState)
			if tc.pending {
				s.propose("conductor", Subtask{Goal: "more"})
			}
			c := tc.change
			c.Vessel = s.name("a")
			s.host.RunChangeHooks(context.Background(), c)

			var folded string
			for _, st := range s.work.States() {
				if st.Vessel == s.name("conductor") && st.Derived {
					folded = st.To
				}
			}
			if folded != tc.folded {
				t.Fatalf("conductor folded to %q, want %q", folded, tc.folded)
			}
			inj := s.host.Injected()
			told := len(inj) == 1 && inj[0].To.Vessel == s.name("a") && strings.Contains(inj[0].Prompt, s.name("conductor"))
			if told != tc.toldReport || (!tc.toldReport && len(inj) != 0) {
				t.Fatalf("report-up prompts %+v, want told=%v", inj, tc.toldReport)
			}
		})
	}
}

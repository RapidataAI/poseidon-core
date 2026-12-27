package moduleapi

import "testing"

func TestPREventState(t *testing.T) {
	for _, tc := range []struct {
		ev   PREvent
		want string
	}{
		{PREvent{Action: "opened"}, PRStateOpen},
		{PREvent{Action: "reopened"}, PRStateOpen},
		{PREvent{Action: "ready_for_review"}, PRStateOpen},
		{PREvent{Action: "closed"}, PRStateClosed},
		{PREvent{Action: "closed", Merged: true}, PRStateMerged},
	} {
		if got := tc.ev.State(); got != tc.want {
			t.Errorf("%+v.State() = %q, want %q", tc.ev, got, tc.want)
		}
	}
}

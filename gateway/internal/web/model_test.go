package web

import "testing"

// The transcript note must name the chosen model and set the "not instant"
// expectation; an empty model reads as a reset to the default.
func TestModelChangeNote(t *testing.T) {
	if got := modelChangeNote("pane-large"); got != "Model changed to pane-large — applies from your next message." {
		t.Errorf("model note = %q", got)
	}
	if got := modelChangeNote(""); got != "Model reset to the default — applies from your next message." {
		t.Errorf("reset note = %q", got)
	}
}

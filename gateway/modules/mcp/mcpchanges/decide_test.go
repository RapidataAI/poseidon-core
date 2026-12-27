package mcpchanges

import (
	"strings"
	"testing"
)

// An owner's outcome prompt clips a long result and points at the route serving it whole; a short
// one carries no pointer.
func TestOutcomePromptPointsAtTheFullResult(t *testing.T) {
	long, short := strings.Repeat("u", resultLimit+1), "ok"
	for _, tc := range []struct {
		result string
		hint   bool
	}{{long, true}, {short, false}} {
		got := outcomePrompt(&Set{ID: 7, State: StateExecuted, Calls: []Call{{Tool: "t", Result: &tc.result}}})
		hint := strings.Contains(got, "poseidon-api /agent/mcp/changes/7")
		if hint != tc.hint || strings.Contains(got, long) {
			t.Errorf("result of %d bytes: hint %t, want %t: %q", len(tc.result), hint, tc.hint, got)
		}
	}
}

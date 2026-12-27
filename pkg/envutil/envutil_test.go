package envutil

import (
	"slices"
	"testing"
	"time"
)

// The value readers keep the variable readers' rules: "0" is a zero duration, which
// callers read as off, while unset and malformed fall back.
func TestValueReaders(t *testing.T) {
	for v, want := range map[string]time.Duration{"": time.Hour, " ": time.Hour, "bogus": time.Hour, "0": 0, " 6h ": 6 * time.Hour} {
		if got := DurationValue(v, time.Hour); got != want {
			t.Errorf("DurationValue(%q) = %v, want %v", v, got, want)
		}
	}
	for v, want := range map[string]bool{"": false, "0": false, "no": false, "true": true, " ON ": true, "1": true} {
		if got := BoolValue(v); got != want {
			t.Errorf("BoolValue(%q) = %v, want %v", v, got, want)
		}
	}
	for v, want := range map[string][]string{"": nil, " , ": nil, "a, b,,c ": {"a", "b", "c"}} {
		if got := StringSliceValue(v); !slices.Equal(got, want) {
			t.Errorf("StringSliceValue(%q) = %#v, want %#v", v, got, want)
		}
	}
}

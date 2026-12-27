package packs

import "testing"

func TestTrimExtraTrailingNewlines(t *testing.T) {
	for in, want := range map[string]string{
		"":           "",
		"a":          "a",
		"a\n":        "a\n",
		"a\n\n\n":    "a\n",
		"a\n\nb\n\n": "a\n\nb\n",
		"\n\n":       "\n",
	} {
		if got := trimExtraTrailingNewlines(in); got != want {
			t.Errorf("trimExtraTrailingNewlines(%q) = %q, want %q", in, got, want)
		}
	}
}

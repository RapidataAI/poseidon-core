package modhost

import (
	"strings"
	"testing"

	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
)

// Only ENABLED's known ids run: unset or empty runs none, unknown ids are ignored, and a
// requirement left out switches its dependent off.
func TestOnlyTheModulesEnabledListsRun(t *testing.T) {
	for _, tc := range []struct {
		name string
		vars map[string]string
		want string
	}{
		{"all", map[string]string{EnvEnabled: "a,b,c"}, "a,b,c"},
		{"some", map[string]string{EnvEnabled: " c , b"}, "b,c"},
		{"one", map[string]string{EnvEnabled: "a"}, "a"},
		{"a requirement left out switches its dependent off", map[string]string{EnvEnabled: "a,c"}, "a"},
		{"unknown ids are ignored", map[string]string{EnvEnabled: "a,ghost,phantom"}, "a"},
		{"unset", nil, ""},
		{"empty", map[string]string{EnvEnabled: ""}, ""},
		{"only commas", map[string]string{EnvEnabled: " , ,"}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, err := New(Config{
				Modules: []moduleapi.Module{
					fakeModule{man: manifest("a", dash("/api/a"))},
					fakeModule{man: manifest("b", dash("/api/b"))},
					fakeModule{man: manifest("c", dash("/api/c"), "b")},
				},
				Getenv: env(tc.vars),
				Log:    quiet,
			})
			if err != nil {
				t.Fatal(err)
			}
			if got := strings.Join(h.EnabledIDs(), ","); got != tc.want {
				t.Fatalf("enabled = %q, want %q", got, tc.want)
			}
		})
	}
}

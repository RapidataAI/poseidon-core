package moduletree

import (
	"slices"
	"strings"
	"testing"

	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
)

func TestFindSharedRouteGaps(t *testing.T) {
	man := moduleapi.Manifest{ID: "tokens", Paths: moduleapi.Paths{Agent: []string{"/agent/tokens"}},
		Shared: moduleapi.SharedRoutes{
			Capabilities: []moduleapi.SharedCapability{{Name: "mint", Title: "Mint"}},
			Gated:        map[string]string{"GET /agent/tokens/mint": "mint"}, Checked: []string{"/agent/tokens/scopes", "/agent/tokens/gone"},
			Allowed:      []string{"GET /agent/tokens/list"},
			AllowedUnder: map[string]string{"/agent/tokens/cards": "board cards", "/agent/tokens/old": "nothing left"},
		}}
	routes := []agentRoutes{{man: man, patterns: []string{
		"GET /agent/tokens/mint", "/agent/tokens/scopes", "GET /agent/tokens/list", "POST /agent/tokens/cards/{id}",
		"GET /agent/tokens/new", "GET /agent/tokens/extra"}}}
	allowed := map[string]string{
		"GET /agent/tokens/extra": "deployment exception",
		"/agent/tokens/scopes":    "also checked",
		"/agent/tokens":           "a prefix is no allowance",
		"/agent/tokens/blank":     " ",
	}
	got := findSharedRouteGaps(routes, allowed)
	for _, want := range []string{
		"tokens: /agent/tokens/scopes is checked in Manifest.Shared and allowed by SharedAllowed /agent/tokens/scopes",
		"tokens: GET /agent/tokens/new has no shared verdict",
		"SharedAllowed /agent/tokens names no agent route",
		"SharedAllowed /agent/tokens/blank: say why",
	} {
		if !slices.ContainsFunc(got, func(g string) bool { return strings.HasPrefix(g, want) }) {
			t.Errorf("missing gap %q in %q", want, got)
		}
	}
	if len(got) != 4 {
		t.Errorf("gaps = %q, want exactly the 4 above", got)
	}
}

// A module whose routes need another module's services registers none alone: it declares them in its manifest.
func TestSharedRoutesOfAModuleThatRegistersNothingAlone(t *testing.T) {
	man := moduleapi.Manifest{ID: "plugin", Paths: moduleapi.Paths{Agent: []string{"/agent/plugin"}}}
	if got := findSharedRouteGaps([]agentRoutes{{man: man}}, nil); len(got) != 1 ||
		!strings.Contains(got[0], "registers no route under /agent/plugin") {
		t.Errorf("gaps = %q", got)
	}
	man.Shared.Checked = []string{"GET /agent/plugin/token"}
	if got := findSharedRouteGaps([]agentRoutes{{man: man}}, nil); len(got) != 0 {
		t.Errorf("gaps with a declared route = %q, want the refusal kept without a stale report", got)
	}
	man.Shared = moduleapi.SharedRoutes{AllowedUnder: map[string]string{"/agent/plugin/cards": "board cards"}}
	if got := findSharedRouteGaps([]agentRoutes{{man: man}}, nil); len(got) != 0 {
		t.Errorf("gaps with an allowed prefix = %q", got)
	}
}

// A tree exception names one registered pattern: a new method on its path, or a subtree, needs its own decision.
func TestSharedAllowedIsExact(t *testing.T) {
	routes := []agentRoutes{{man: moduleapi.Manifest{ID: "x"}, patterns: []string{"GET /agent/x/list", "POST /agent/x/list"}}}
	got := findSharedRouteGaps(routes, map[string]string{"GET /agent/x/list": "reads", "/agent/x/": "all of it",
		"/agent/x/list": "every method"})
	for _, want := range []string{"x: POST /agent/x/list has no shared verdict", "SharedAllowed /agent/x/ serves a subtree",
		"SharedAllowed /agent/x/list names no agent route"} {
		if !slices.ContainsFunc(got, func(g string) bool { return strings.HasPrefix(g, want) }) {
			t.Errorf("missing gap %q in %q", want, got)
		}
	}
	if len(got) != 3 {
		t.Errorf("gaps = %q, want exactly the 3 above", got)
	}
}

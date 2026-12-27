package server

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/RapidataAI/poseidon-core/gateway/internal/agentapi"
)

// Every /agent route is either noted in the calling chat or quiet for a stated reason, so a
// new write endpoint cannot ship without deciding whether the person sees it.
func TestEveryAgentRouteDecidesItsChatNote(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	route := regexp.MustCompile(`Handle(?:Func)?\("(/agent/[^"]*)"`)
	wrapped := regexp.MustCompile(`\.Wrap\("(/agent/[^"]*)"`)
	routes, wraps := map[string]bool{}, map[string]bool{}
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range route.FindAllStringSubmatch(string(b), -1) {
			routes[m[1]] = true
		}
		for _, m := range wrapped.FindAllStringSubmatch(string(b), -1) {
			wraps[m[1]] = true
		}
	}
	if len(routes) < 15 {
		t.Fatalf("found only %d /agent routes; the route pattern no longer matches how they are registered", len(routes))
	}

	decided := map[string]int{}
	for r := range agentapi.NotedRoutes {
		decided[r]++
	}
	for _, r := range agentapi.InHandlerNotedRoutes {
		decided[r]++
	}
	for r, why := range agentapi.QuietRoutes {
		decided[r]++
		if strings.TrimSpace(why) == "" {
			t.Errorf("%s is quiet without a reason", r)
		}
	}
	for r := range routes {
		switch decided[r] {
		case 0:
			t.Errorf("%s is neither in agentapi.NotedRoutes nor agentapi.QuietRoutes", r)
		case 1:
		default:
			t.Errorf("%s is listed more than once", r)
		}
	}
	for r := range decided {
		if !routes[r] {
			t.Errorf("%s is listed but no longer registered", r)
		}
	}
	for r := range agentapi.NotedRoutes {
		if !wraps[r] {
			t.Errorf("%s has a describer but its registration is not wrapped with notes.Wrap", r)
		}
	}
	for r := range wraps {
		if _, ok := agentapi.NotedRoutes[r]; !ok {
			t.Errorf("%s is wrapped without a describer", r)
		}
	}
}

// Every core /agent/* route must be explicitly classified by the central shared gate; a module's routes take
// their verdict from its Manifest.Shared (TestEveryAgentRouteHasASharedVerdict in gateway/modules).
func TestEveryAgentRouteClassifiedForSharedGate(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	re := regexp.MustCompile(`(?:Handle(?:Func)?\(|route\s*=\s*)"(?:[A-Z]+ )?(/agent/[^"]*)"`)
	found := 0
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range re.FindAllStringSubmatch(string(b), -1) {
			found++
			if !agentapi.SharedRouteClassified(m[1]) {
				t.Errorf("%s: route %q is not classified in agentapi.SharedRouteClassified", f, m[1])
			}
		}
	}
	if found < 15 {
		t.Fatalf("found only %d core /agent routes", found)
	}
}

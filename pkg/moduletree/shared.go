package moduletree

import (
	"slices"
	"sort"
	"strings"
	"testing"

	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi/moduletest"
)

// CheckSharedRoutes provisions each of the tree's modules and fails every agent route without exactly one verdict
// (Manifest.Shared or the tree's SharedAllowed); core's own routes are the central gate's.
func CheckSharedRoutes(t *testing.T, tr Tree) {
	modules := make([]agentRoutes, 0, len(tr.Modules))
	ids := map[string]bool{}
	for _, m := range tr.Modules {
		man := m.Manifest()
		ids[man.ID] = true
		t.Run(man.ID, func(t *testing.T) {
			var patterns []string
			for _, r := range moduletest.New(t, m, tr.SharedOptions[man.ID]...).Routes() {
				if r.Surface == moduleapi.SurfaceAgent {
					patterns = append(patterns, r.Pattern)
				}
			}
			modules = append(modules, agentRoutes{man: man, patterns: patterns})
		})
	}
	for id := range tr.SharedOptions {
		if !ids[id] {
			t.Errorf("SharedOptions names %s, which is not one of the tree's modules", id)
		}
	}
	for _, gap := range findSharedRouteGaps(modules, tr.SharedAllowed) {
		t.Error(gap)
	}
}

// agentRoutes is one module's manifest and the agent patterns it registered.
type agentRoutes struct {
	man      moduleapi.Manifest
	patterns []string
}

// findSharedRouteGaps lists each agent route without exactly one shared verdict. A manifest entry naming no route
// passes: it may be one the module registers only when configured, which the gateway logs where it is not.
func findSharedRouteGaps(modules []agentRoutes, allowed map[string]string) []string {
	var gaps []string
	used := map[string]bool{}
	for _, m := range modules {
		under := func(prefix string) func(string) bool {
			return func(p string) bool {
				_, path := moduleapi.SplitPattern(p)
				return moduleapi.Covers(strings.TrimSuffix(prefix, "/"), path)
			}
		}
		for _, p := range m.patterns {
			key := ""
			if _, ok := allowed[p]; ok {
				key = p
			}
			verdict := m.man.Shared.Verdict(p)
			switch {
			case verdict != "" && key != "":
				gaps = append(gaps, m.man.ID+": "+p+" is "+verdict+" in Manifest.Shared and allowed by SharedAllowed "+
					key+": keep one verdict")
			case verdict == "" && key == "":
				gaps = append(gaps, m.man.ID+": "+p+" has no shared verdict: list it in its Manifest.Shared "+
					"(Gated, Checked or Allowed)")
			}
			if key != "" {
				used[key] = true
			}
		}
		for _, prefix := range m.man.Paths.Agent {
			if slices.ContainsFunc(m.patterns, under(prefix)) {
				continue
			}
			declared := slices.ContainsFunc(m.man.Shared.Entries(), under(prefix))
			for k := range m.man.Shared.AllowedUnder {
				declared = declared || under(prefix)(k)
			}
			if !declared {
				gaps = append(gaps, m.man.ID+": registers no route under "+prefix+" when provisioned alone, so its "+
					"routes go unchecked: configure it in SharedOptions, else declare its routes in Manifest.Shared")
			}
		}
	}
	keys := make([]string, 0, len(allowed))
	for k := range allowed {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		switch {
		case moduleapi.IsCatchAll(k):
			gaps = append(gaps, "SharedAllowed "+k+" serves a subtree: its module allows it in Manifest.Shared.AllowedUnder")
		case strings.TrimSpace(allowed[k]) == "":
			gaps = append(gaps, "SharedAllowed "+k+": say why a shared vessel may call it")
		case !used[k]:
			gaps = append(gaps, "SharedAllowed "+k+" names no agent route of the tree's modules")
		}
	}
	return gaps
}

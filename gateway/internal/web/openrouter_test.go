package web

import (
	"net/http"
	"testing"

	"github.com/RapidataAI/poseidon-core/gateway/internal/agents"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
)

// needsOpenRouterKey is the refusal openRouterAgents' module words for a missing key.
const needsOpenRouterKey = "add an OpenRouter key"

// routerHarness is the harness openRouterAgents' module serves.
const routerHarness = "router-cli"

// openRouterAgents serves a harness and openrouter/ models the way an OpenRouter module does: a
// vessel on either mounts the OpenRouter key core stores.
func openRouterAgents(t *testing.T) *agents.Registry {
	t.Helper()
	reg := agents.New()
	ids := moduleapi.AgentIDs{Harnesses: []string{routerHarness}, ModelPrefixes: []string{"openrouter/"}}
	if err := reg.Declare("openrouter", ids, func() agents.State { return agents.Serving }); err != nil {
		t.Fatal(err)
	}
	if err := reg.AddKeys("openrouter", func(moduleapi.AgentSelection, moduleapi.SpawnVia) []moduleapi.AgentKey {
		return []moduleapi.AgentKey{{Kind: "openrouter", Label: "OpenRouter", Missing: &moduleapi.SpawnError{
			Status: http.StatusPreconditionRequired, Code: "needs_openrouter_key", Message: needsOpenRouterKey}}}
	}); err != nil {
		t.Fatal(err)
	}
	return reg
}

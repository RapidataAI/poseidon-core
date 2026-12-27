package spawn

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/RapidataAI/poseidon-core/gateway/internal/agents"
	"github.com/RapidataAI/poseidon-core/gateway/internal/agents/agentstest"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
)

// A spawn on a module's agent that is off, failed or missing its key is refused in the
// module's words; a key lookup that fails is core's 500 naming the key.
func TestPrepareRefusesWithoutTheModulesKey(t *testing.T) {
	ctx := context.Background()
	cases := []struct {
		name  string
		creds fakeCreds
		req   moduleapi.SpawnRequest
		want  string
		code  int
		relay agents.State
	}{
		{"router harness without a key", registered(t), moduleapi.SpawnRequest{OwnerID: ownerID, Harness: routerHarness},
			`{"error":"needs_openrouter_key","message":"` + needsOpenRouterKey + `"}`, http.StatusPreconditionRequired, agents.Serving},
		{"openrouter model without a key", registered(t), moduleapi.SpawnRequest{OwnerID: ownerID, Model: "openrouter/x/y"},
			`{"error":"needs_openrouter_key","message":"` + needsOpenRouterKey + `"}`, http.StatusPreconditionRequired, agents.Serving},
		{"a split's router child without a key", registered(t), moduleapi.SpawnRequest{Harness: routerHarness,
			From: &moduleapi.SpawnFrom{Vessel: "session-spawn-parent"}},
			`{"error":"needs_openrouter_key","message":"` + needsOpenRouterKey + ` for a split"}`, http.StatusPreconditionRequired, agents.Serving},
		{"openrouter lookup fails", fakeCreds{Store: ownerStore(t, owner), orErr: errors.New("down")},
			moduleapi.SpawnRequest{OwnerID: ownerID, Harness: routerHarness},
			`{"error":"internal","message":"failed to check OpenRouter credential"}`, http.StatusInternalServerError, agents.Serving},
		{"relay module disabled", registered(t), moduleapi.SpawnRequest{OwnerID: ownerID, Harness: agentstest.RelayHarness},
			`{"error":"module_disabled","message":"harness \"relay\" needs the relay module, which is not enabled on this deployment"}`,
			http.StatusBadRequest, agents.Disabled},
		{"relay module failed", registered(t), moduleapi.SpawnRequest{OwnerID: ownerID, Harness: agentstest.RelayHarness},
			`{"error":"module_unavailable","message":"harness \"relay\" needs the relay module, which failed to start on this gateway"}`,
			http.StatusServiceUnavailable, agents.Failed},
	}
	for _, tc := range cases {
		s := &Service{DefaultHarness: agentstest.Harness, creds: tc.creds, Agents: paneAgents(t, agents.Serving, tc.relay, tc.creds.Store),
			Vessel: parentVessel}
		_, err := s.Prepare(ctx, tc.req)
		if _, ok := errors.AsType[*moduleapi.SpawnError](err); !ok {
			t.Errorf("%s: Prepare = %v, want a *SpawnError", tc.name, err)
			continue
		}
		rec := written(t, err)
		if rec.Code != tc.code || strings.TrimSpace(rec.Body.String()) != tc.want {
			t.Errorf("%s: wrote %d %s, want %d %s", tc.name, rec.Code, rec.Body, tc.code, tc.want)
		}
	}
	creds := registered(t)
	s := paneService(t, &creds)
	if _, err := s.Prepare(ctx, moduleapi.SpawnRequest{OwnerID: ownerID, Harness: agentstest.RelayHarness}); err != nil {
		t.Fatalf("a serving module's harness: %v", err)
	}
}

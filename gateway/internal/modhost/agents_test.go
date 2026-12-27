package modhost

import (
	"context"
	"errors"
	"net/http"
	"testing"

	"github.com/RapidataAI/poseidon-core/pkg/moduleapi/moduletest"

	"github.com/RapidataAI/poseidon-core/gateway/internal/agents"
	"github.com/RapidataAI/poseidon-core/pkg/harness"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
)

func agentModule(id string, ids moduleapi.AgentIDs, fail bool) fakeModule {
	man := manifest(id, moduleapi.Paths{})
	man.Agents = ids
	for _, id := range ids.Harnesses {
		man.Harnesses = append(man.Harnesses, moduleapi.Harness{ID: id, Adapter: harness.Pane(harness.PaneSpec{Name: id})})
	}
	return fakeModule{man: man, provision: func(h moduleapi.Host) error {
		h.Agents().Keys(func(moduleapi.AgentSelection, moduleapi.SpawnVia) []moduleapi.AgentKey {
			return []moduleapi.AgentKey{{Kind: id, Label: id}}
		})
		if fail {
			return errors.New("boom")
		}
		return nil
	}}
}

// A module's agent ids are served while it is provisioned and refused by its id while it is off
// or failed; a failed module's keys are withdrawn, one claiming core's id fails, core keeping it,
// and so does one whose legacy key another module's harness reserves.
func TestModuleAgents(t *testing.T) {
	serves := agentModule("serves", moduleapi.AgentIDs{Harnesses: []string{"on-cli"}}, false)
	serves.man.Harnesses[0].ReservedEnvPrefixes = []string{"ON_CLI_"}
	squatter := agentModule("squatter", moduleapi.AgentIDs{Harnesses: []string{"squat-cli"}}, false)
	squatter.man.LegacyCredentialKeys = []string{"ON_CLI_TOKEN"}
	mods := []moduleapi.Module{
		serves, squatter,
		agentModule("switched-off", moduleapi.AgentIDs{Providers: []string{"off"}}, false),
		agentModule("broken", moduleapi.AgentIDs{ModelPrefixes: []string{"broken/"}}, true),
		agentModule("thief", moduleapi.AgentIDs{Harnesses: []string{"claimed"}}, false),
	}
	reg := agents.New()
	reg.Log = quiet
	if err := reg.Core("core-feature", moduleapi.AgentIDs{Harnesses: []string{"claimed"}}, nil); err != nil {
		t.Fatal(err)
	}
	h, err := New(Config{Modules: mods, Log: quiet, Getenv: env(map[string]string{
		EnvEnabled: "serves,broken,thief,squatter",
	})})
	if err != nil {
		t.Fatal(err)
	}
	h.Provision(context.Background(), Services{Authz: moduletest.AllowAll{}, Agents: reg})
	reg.Seal()

	for sel, want := range map[moduleapi.AgentSelection]int{
		{Harness: "on-cli"}:      0,
		{Harness: "claimed"}:     0,
		{Provider: "off"}:        http.StatusBadRequest,
		{Model: "broken/model"}:  http.StatusServiceUnavailable,
		{Harness: "nobody-else"}: http.StatusBadRequest,
	} {
		got := 0
		if se := reg.Check(sel); se != nil {
			got = se.Status
		}
		if got != want {
			t.Errorf("Check(%+v) = %d, want %d", sel, got, want)
		}
	}
	if keys := reg.Keys(moduleapi.AgentSelection{Harness: "on-cli"}, moduleapi.ViaDashboard); len(keys) != 1 || keys[0].Kind != "serves" {
		t.Errorf("serving module's keys = %+v", keys)
	}
	if keys := reg.Keys(moduleapi.AgentSelection{Model: "broken/model"}, moduleapi.ViaDashboard); len(keys) != 0 {
		t.Errorf("failed module's keys = %+v, want withdrawn", keys)
	}
	statuses := map[string]Status{}
	for _, m := range h.order {
		statuses[m.man.ID] = m.status()
	}
	for id, want := range map[string]Status{"serves": StatusOK, "thief": StatusFailed, "squatter": StatusFailed} {
		if statuses[id] != want {
			t.Errorf("%s: status %v, want %v", id, statuses[id], want)
		}
	}
}

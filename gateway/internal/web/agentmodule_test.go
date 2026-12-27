package web

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"sigs.k8s.io/controller-runtime/pkg/client"

	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"
	"github.com/RapidataAI/poseidon-core/gateway/internal/agents"
	"github.com/RapidataAI/poseidon-core/gateway/internal/agents/agentstest"
	"github.com/RapidataAI/poseidon-core/gateway/internal/usercreds"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
)

// paneAgents is a registry whose fake pane module is in state and mounts from store, beside a serving relay.
func paneAgents(t *testing.T, state agents.State, store *usercreds.Store) *agents.Registry {
	t.Helper()
	reg := agents.New()
	ids := moduleapi.AgentIDs{Harnesses: []string{agentstest.Harness}, ModelPrefixes: []string{agentstest.ModelPrefix}}
	if err := reg.Declare(agentstest.Module, ids, func() agents.State { return state }); err != nil {
		t.Fatal(err)
	}
	if err := reg.AddMounts(agentstest.Module, store.ModuleKeys(agentstest.Module+"-").ByUser, agentstest.Mount); err != nil {
		t.Fatal(err)
	}
	agentstest.DeclareRelay(t, reg)
	return reg
}

// dropPaneToken removes the fake module's token from userID.
func dropPaneToken(t *testing.T, store *usercreds.Store, userID string) {
	t.Helper()
	err := store.ModuleKeys(agentstest.Module+"-").Mutate(context.Background(), userID, func(k map[string][]byte) error {
		delete(k, agentstest.TokenKey)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

// paneTokenMounted reports whether refs mount the fake module's token.
func paneTokenMounted(refs []poseidonv1alpha1.CredentialRef) bool {
	for _, r := range refs {
		if r.EnvMapping[agentstest.TokenKey] == agentstest.TokenEnv {
			return true
		}
	}
	return false
}

// A dashboard spawn needs the agent module's credential only on its own harness, else gets its refusal
// and no Vessel; a serving module mounts the owner's on every vessel, a disabled one none.
func TestCreateSessionAgentModule(t *testing.T) {
	for _, tc := range []struct {
		name     string
		state    agents.State
		token    bool
		body     string
		code     int
		mounted  bool
		defaultH poseidonv1alpha1.VesselHarness
		harness  poseidonv1alpha1.VesselHarness
	}{
		{"relay without a pane token", agents.Serving, false, `{"prompt":"x","harness":"relay"}`, http.StatusCreated, false, "pane", "relay"},
		{"relay rides along", agents.Serving, true, `{"prompt":"x","harness":"relay"}`, http.StatusCreated, true, "pane", "relay"},
		{"pane off: relay mounts none", agents.Disabled, true, `{"prompt":"x","harness":"relay"}`, http.StatusCreated, false, "pane", "relay"},
		{"pane off: pane refused", agents.Disabled, true, `{"prompt":"x"}`, http.StatusBadRequest, false, "pane", ""},
		{"pane off: pane-* refused", agents.Disabled, true, `{"prompt":"x","model":"pane-large"}`, http.StatusBadRequest, false, "pane", ""},
		{"pane off: default harness relay", agents.Disabled, true, `{"prompt":"x","harness":""}`, http.StatusCreated, false, "relay", "relay"},
		{"pane with its token", agents.Serving, true, `{"prompt":"x"}`, http.StatusCreated, true, "pane", "pane"},
		{"pane without a token", agents.Serving, false, `{"prompt":"x"}`, http.StatusPreconditionRequired, false, "pane", ""},
		{"no default harness: a request naming none is refused", agents.Serving, true, `{"prompt":"x"}`, http.StatusBadRequest, false, "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newTestHandler(t)
			h.agents = paneAgents(t, tc.state, h.userCreds)
			h.defaultHarness = tc.defaultH
			if !tc.token {
				dropPaneToken(t, h.userCreds, testUserID(testUserEmail))
			}
			resp, code, body := doCreateRequest(t, h, tc.body)
			if code != tc.code {
				t.Fatalf("status = %d, want %d (body=%s)", code, tc.code, body)
			}
			if code != http.StatusCreated {
				var list poseidonv1alpha1.VesselList
				if err := h.k8s.List(context.Background(), &list); err != nil || len(list.Items) != 0 {
					t.Fatalf("a refusal left %d vessels (%v)", len(list.Items), err)
				}
				if code == http.StatusPreconditionRequired && !strings.Contains(body, moduleapi.NoCredentialsMessage) {
					t.Fatalf("body = %s, want the module's refusal", body)
				}
				return
			}
			var v poseidonv1alpha1.Vessel
			if err := h.k8s.Get(context.Background(), client.ObjectKey{Namespace: "poseidon", Name: resp.Name}, &v); err != nil {
				t.Fatal(err)
			}
			if mounted := paneTokenMounted(v.Spec.CredentialRefs); mounted != tc.mounted {
				t.Errorf("pane token mounted = %v, want %v (refs %+v)", mounted, tc.mounted, v.Spec.CredentialRefs)
			}
			if v.Spec.Harness != tc.harness {
				t.Errorf("harness = %q, want %q", v.Spec.Harness, tc.harness)
			}
		})
	}
}

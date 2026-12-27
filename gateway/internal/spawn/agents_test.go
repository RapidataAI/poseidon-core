package spawn

import (
	"context"
	"net/http"
	"slices"
	"testing"

	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"
	"github.com/RapidataAI/poseidon-core/gateway/internal/agents"
	"github.com/RapidataAI/poseidon-core/gateway/internal/agents/agentstest"
	"github.com/RapidataAI/poseidon-core/gateway/internal/usercreds"
	"github.com/RapidataAI/poseidon-core/pkg/k8stest"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
)

// needsOpenRouterKey is the refusal paneAgents' openrouter module words for a missing key.
const needsOpenRouterKey = "add an OpenRouter key"

// fakeCreds is the owners' credential Secrets in Store, beside a deployment-wide OpenRouter key.
type fakeCreds struct {
	*usercreds.Store
	sharedKey bool
	orErr     error
	secretErr error
}

func (f fakeCreds) AgentKeyRef(context.Context, string, string) (poseidonv1alpha1.CredentialRef, bool, error) {
	if f.orErr != nil || !f.sharedKey {
		return poseidonv1alpha1.CredentialRef{}, false, f.orErr
	}
	return poseidonv1alpha1.CredentialRef{SecretRef: "or-secret", EnvMapping: map[string]string{"OPENROUTER_API_KEY": "key"}},
		true, nil
}

func (f fakeCreds) OwnerSecret(ctx context.Context, userID string) (string, bool, error) {
	if f.secretErr != nil {
		return "", false, f.secretErr
	}
	return f.Store.OwnerSecret(ctx, userID)
}

// ownerStore holds the fake pane module's token for each of emails' people.
func ownerStore(t *testing.T, emails ...string) *usercreds.Store {
	t.Helper()
	store := usercreds.NewStore(k8stest.NewClient(), "poseidon")
	for _, email := range emails {
		agentstest.Give(t, store, idOf[email])
	}
	return store
}

// registered is the test owner with their pane token, and no shared OpenRouter key.
func registered(t *testing.T) fakeCreds { return fakeCreds{Store: ownerStore(t, owner)} }

// paneRef is the mount of email's pane token, as a spawn request records it.
func paneRef(email string) map[string]any {
	return map[string]any{"secretRef": usercreds.SecretName(idOf[email]),
		"envMapping": map[string]any{agentstest.TokenKey: agentstest.TokenEnv}}
}

func serving() agents.State { return agents.Serving }

// routerHarness is the openrouter module's harness in paneAgents.
const routerHarness = "router-cli"

// paneAgents is a registry whose pane module is in pane and mounts from store, beside relay in relay and an
// openrouter module whose harness and openrouter/ models mount the OpenRouter key core stores.
func paneAgents(t *testing.T, pane, relay agents.State, store *usercreds.Store) *agents.Registry {
	t.Helper()
	reg := agents.New()
	ids := moduleapi.AgentIDs{Harnesses: []string{agentstest.Harness}, ModelPrefixes: []string{agentstest.ModelPrefix}}
	if err := reg.Declare(agentstest.Module, ids, func() agents.State { return pane }); err != nil {
		t.Fatal(err)
	}
	agents.Describe(agentstest.Module, ids, []moduleapi.Harness{agentstest.Descriptor})
	read := func(context.Context, string) (map[string][]byte, error) { return map[string][]byte{}, nil }
	if store != nil {
		read = store.ModuleKeys(agentstest.Module + "-").ByUser
	}
	if err := reg.AddMounts(agentstest.Module, read, agentstest.Mount); err != nil {
		t.Fatal(err)
	}
	if err := reg.Declare(agentstest.RelayModule, agentstest.RelayIDs, func() agents.State { return relay }); err != nil {
		t.Fatal(err)
	}
	agents.Describe(agentstest.RelayModule, agentstest.RelayIDs, []moduleapi.Harness{agentstest.RelayDescriptor})
	orIDs := moduleapi.AgentIDs{Harnesses: []string{routerHarness}, ModelPrefixes: []string{"openrouter/"}}
	if err := reg.Declare("openrouter", orIDs, serving); err != nil {
		t.Fatal(err)
	}
	if err := reg.AddKeys("openrouter", func(_ moduleapi.AgentSelection, via moduleapi.SpawnVia) []moduleapi.AgentKey {
		msg := needsOpenRouterKey
		if via == moduleapi.ViaDecomposition {
			msg += " for a split"
		}
		return []moduleapi.AgentKey{{Kind: "openrouter", Label: "OpenRouter", Missing: &moduleapi.SpawnError{
			Status: http.StatusPreconditionRequired, Code: "needs_openrouter_key", Message: msg}}}
	}); err != nil {
		t.Fatal(err)
	}
	return reg
}

// paneService spawns on the pane harness by default, every module serving; nil creds is no credential store.
func paneService(t *testing.T, creds *fakeCreds) *Service {
	t.Helper()
	s := &Service{DefaultHarness: agentstest.Harness, Agents: paneAgents(t, agents.Serving, agents.Serving, nil)}
	if creds != nil {
		s.creds, s.Agents = *creds, paneAgents(t, agents.Serving, agents.Serving, creds.Store)
	}
	return s
}

// The pane module mounts its owner's token on every vessel while it serves and refuses a pane vessel
// without it; while it is off it mounts nothing and its vessels are refused.
func TestPrepareMountsTheModulesCredential(t *testing.T) {
	ctx := context.Background()
	none := fakeCreds{Store: ownerStore(t), sharedKey: true}
	has := fakeCreds{Store: ownerStore(t, owner), sharedKey: true}
	token := usercreds.SecretName(ownerID)
	harnesses := []moduleapi.SpawnRequest{
		{Harness: agentstest.RelayHarness}, {Harness: routerHarness},
	}
	for _, tc := range []struct {
		name    string
		state   agents.State
		creds   fakeCreds
		reqs    []moduleapi.SpawnRequest
		secrets []string // relay mounts no OpenRouter key; the router harness does
		code    string
	}{
		{"pane without a token", agents.Serving, none, []moduleapi.SpawnRequest{{}}, nil, "missing_credentials"},
		{"pane with a token", agents.Serving, has, []moduleapi.SpawnRequest{{}, {Model: agentstest.Model}}, []string{token}, ""},
		{"other harnesses without a token", agents.Serving, none, harnesses, nil, ""},
		{"other harnesses ride along", agents.Serving, has, harnesses, []string{token}, ""},
		{"pane off: other harnesses mount none", agents.Disabled, has, harnesses, nil, ""},
		{"pane off: refused", agents.Disabled, has, []moduleapi.SpawnRequest{{Harness: agentstest.Harness},
			{Harness: routerHarness, Model: agentstest.Model}}, nil, "module_disabled"},
		{"pane failed: refused", agents.Failed, has, []moduleapi.SpawnRequest{{Harness: agentstest.Harness}}, nil, "module_unavailable"},
	} {
		s := &Service{DefaultHarness: agentstest.Harness, creds: tc.creds, Agents: paneAgents(t, tc.state, agents.Serving, tc.creds.Store)}
		for _, req := range tc.reqs {
			req.OwnerID = ownerID
			p, err := s.Prepare(ctx, req)
			if tc.code != "" {
				if !hasCode(err, tc.code) {
					t.Errorf("%s: Prepare(%+v) = %v, want %s", tc.name, req, err, tc.code)
				}
				continue
			}
			if err != nil {
				t.Errorf("%s: Prepare(%+v) = %v", tc.name, req, err)
				continue
			}
			var got []string
			for _, r := range p.(*plan).refs {
				if r.SecretRef != "or-secret" {
					got = append(got, r.SecretRef)
				}
			}
			if !slices.Equal(got, tc.secrets) {
				t.Errorf("%s: Prepare(%+v) mounts %v, want %v", tc.name, req, got, tc.secrets)
			}
		}
	}
}

// A spawn naming no agent runs the default harness; one naming any part of an agent keeps it.
func TestPrepareDefaultHarness(t *testing.T) {
	ctx := context.Background()
	s := &Service{creds: fakeCreds{Store: ownerStore(t)}, Agents: paneAgents(t, agents.Disabled, agents.Serving, nil), DefaultHarness: agentstest.RelayHarness}
	p, err := s.Prepare(ctx, moduleapi.SpawnRequest{OwnerID: ownerID})
	if err != nil {
		t.Fatal(err)
	}
	if req := p.(*plan).req; req.Harness != agentstest.RelayHarness || req.Provider != agentstest.RelayProvider || req.Model != agentstest.RelayModel {
		t.Errorf("default spawn runs %q/%q/%q, want the relay agent", req.Harness, req.Provider, req.Model)
	}
	if _, err := s.Prepare(ctx, moduleapi.SpawnRequest{OwnerID: ownerID, Model: agentstest.Model}); !hasCode(err, "module_disabled") {
		t.Errorf("a named pane model = %v, want module_disabled", err)
	}
}

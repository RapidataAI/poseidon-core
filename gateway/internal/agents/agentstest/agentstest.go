// Package agentstest declares fake harness modules on core's agent registry, for core's tests: a
// pane harness that forks and rewinds, mounts its owner's one token and refuses an owner without it,
// and a relay harness that brings its own provider and model family.
package agentstest

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/RapidataAI/poseidon-core/gateway/internal/agents"
	"github.com/RapidataAI/poseidon-core/gateway/internal/usercreds"
	"github.com/RapidataAI/poseidon-core/pkg/harness"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
)

// The fake module's ids and its one key, as a vessel mounts it.
const (
	Module      = "pane"
	Harness     = "pane"
	ModelPrefix = "pane-"
	Model       = "pane-large"
	TokenKey    = "pane-token"
	TokenEnv    = "PANE_TOKEN"
	// Choice is the one entry a credential switch may pick.
	Choice = "main"
)

// Descriptor is the fake harness, as its module describes it.
var Descriptor = moduleapi.Harness{
	ID: Harness, Providers: []string{moduleapi.NativeProvider},
	Adapter: harness.Pane(harness.PaneSpec{Name: Harness,
		Fork: func(harness.Delivery) string { return "" }, Rewind: func(harness.Delivery) string { return "" }}),
	ToolKinds:              map[string]string{"question": moduleapi.ToolSkip, "bash": moduleapi.ToolShell, "read": moduleapi.ToolRead},
	ReservedEnvPrefixes:    []string{"PANE_"},
	InjectedPromptPrefixes: []string{"<system-reminder"},
}

// Declare declares the fake module on r, serving, and describes its harness; store holds its keys (nil: none).
func Declare(t testing.TB, r *agents.Registry, store *usercreds.Store) {
	t.Helper()
	ids := moduleapi.AgentIDs{Harnesses: []string{Harness}, ModelPrefixes: []string{ModelPrefix}}
	if err := r.Declare(Module, ids, func() agents.State { return agents.Serving }); err != nil {
		t.Fatal(err)
	}
	agents.Describe(Module, ids, []moduleapi.Harness{Descriptor})
	read := func(context.Context, string) (map[string][]byte, error) { return map[string][]byte{}, nil }
	if store != nil {
		read = store.ModuleKeys(Module + "-").ByUser
	}
	if err := r.AddMounts(Module, read, Mount); err != nil {
		t.Fatal(err)
	}
}

// Mount mounts the owner's token on every vessel, and refuses one on the fake harness without it.
func Mount(_ context.Context, req moduleapi.AgentMountRequest, keys map[string][]byte) (map[string]string, *moduleapi.SpawnError) {
	if req.Choice != "" && req.Choice != Choice {
		return nil, &moduleapi.SpawnError{Status: http.StatusNotFound, Code: "token_not_found", Message: "no such token"}
	}
	if len(keys[TokenKey]) > 0 {
		return map[string]string{TokenKey: TokenEnv}, nil
	}
	if !req.Own {
		return nil, nil
	}
	return nil, &moduleapi.SpawnError{Status: http.StatusPreconditionRequired, Code: "missing_credentials",
		Message: moduleapi.NoCredentialsMessage, Err: moduleapi.ErrNoCredentials}
}

// Give stores the fake module's token for userID, returning their Secret's name.
func Give(t testing.TB, store *usercreds.Store, userID string) string {
	t.Helper()
	err := store.ModuleKeys(Module+"-").Mutate(context.Background(), userID, func(k map[string][]byte) error {
		k[TokenKey] = []byte("token-of-" + userID)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return usercreds.SecretName(userID)
}

// The relay module's ids: a harness that runs only on its own provider and its own model family.
const (
	RelayModule      = "relay"
	RelayHarness     = "relay"
	RelayProvider    = "relay"
	RelayModelPrefix = "relay-"
	RelayModel       = "relay-default"
)

// RelayDescriptor is the relay harness, as its module describes it.
var RelayDescriptor = moduleapi.Harness{
	ID: RelayHarness, DefaultModel: RelayModel, DefaultProvider: RelayProvider, Providers: []string{RelayProvider},
	Adapter: harness.Pane(harness.PaneSpec{Name: RelayHarness}),
	ValidateModel: func(provider, model string) error {
		switch {
		case provider != RelayProvider:
			return fmt.Errorf("harness relay cannot pair with provider %q", provider)
		case model != "" && !strings.HasPrefix(model, RelayModelPrefix):
			return fmt.Errorf("the relay harness runs only %s models, not %q", RelayModelPrefix, model)
		}
		return nil
	},
	ToolKinds:           map[string]string{"exec_command": moduleapi.ToolShell},
	TranscriptStores:    []string{".relay/sessions/"},
	ReservedEnvPrefixes: []string{"RELAY_"},
}

// RelayIDs are the relay module's declared ids.
var RelayIDs = moduleapi.AgentIDs{Providers: []string{RelayProvider}, Harnesses: []string{RelayHarness},
	ModelPrefixes: []string{RelayModelPrefix}}

// DeclareRelay declares the relay module on r, serving, and describes its harness.
func DeclareRelay(t testing.TB, r *agents.Registry) {
	t.Helper()
	if err := r.Declare(RelayModule, RelayIDs, func() agents.State { return agents.Serving }); err != nil {
		t.Fatal(err)
	}
	agents.Describe(RelayModule, RelayIDs, []moduleapi.Harness{RelayDescriptor})
}

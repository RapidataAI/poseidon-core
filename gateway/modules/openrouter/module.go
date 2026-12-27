package openrouter

import (
	"context"
	"fmt"
	"os"
	"strings"

	"github.com/RapidataAI/poseidon-core/gateway/modules/openrouter/operator"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
	"github.com/RapidataAI/poseidon-core/pkg/openrouterapi"
)

// ID names the module's Helm key and dashboard module.
const ID = openrouterapi.ModuleID

type module struct {
	catalog   func() *Catalog
	endpoints []Endpoint
	// endpointsErr fails Provision: a deployment that configured an endpoint must not boot without it.
	endpointsErr error
}

// New returns the OpenRouter module: the OpenCode harness, openrouter/ models and their catalog, the
// deployment's OpenAI-compatible endpoint (EndpointsEnv), plus the OpenRouter key on every vessel whose owner
// or deployment has one, for its tools.
func New() moduleapi.Module {
	eps, err := parseEndpoints(os.Getenv("POSEIDON_OPENCODE_PROVIDERS"))
	return module{catalog: func() *Catalog { return NewCatalog(nil, 0) }, endpoints: eps, endpointsErr: err}
}

// agentIDs are the OpenCode harness, openrouter/ models and each endpoint's prefix; a prefix another
// module claims fails the gateway's boot by name.
func (m module) agentIDs() moduleapi.AgentIDs {
	ids := moduleapi.AgentIDs{Harnesses: []string{operator.OpenCodeID}, ModelPrefixes: []string{openrouterapi.ModelPrefix}}
	for _, ep := range m.endpoints {
		ids.ModelPrefixes = append(ids.ModelPrefixes, ep.ID+"/")
	}
	return ids
}

func (m module) Manifest() moduleapi.Manifest {
	// With an endpoint the pod picks the default: OpenRouter's when it has the key, else the endpoint's first model.
	defaultModel, exclusive := operator.OpenCodeDefaultModel, ""
	if len(m.endpoints) > 0 {
		defaultModel, exclusive = "", m.endpoints[0].ID+"/"
	}
	return moduleapi.Manifest{
		ID:              ID,
		Title:           "OpenRouter",
		Owners:          []string{"@LucStr"},
		Agents:          m.agentIDs(),
		CredentialKinds: []moduleapi.CredentialKind{openrouterapi.CredentialKind},
		Settings:        []moduleapi.Setting{{Env: "POSEIDON_OPENCODE_PROVIDERS", Kind: moduleapi.SettingJSON}},
		Harnesses: []moduleapi.Harness{
			{
				ID: operator.OpenCodeID, Adapter: operator.OpenCode(),
				DefaultModel: defaultModel, DefaultProvider: moduleapi.NativeProvider,
				Providers: []string{moduleapi.NativeProvider}, ValidateModel: m.validateModel(operator.OpenCodeID),
				ExclusiveModelPrefix: exclusive,
				ToolKinds: map[string]string{
					"question": moduleapi.ToolSkip, "bash": moduleapi.ToolShell, "read": moduleapi.ToolRead,
					"grep": moduleapi.ToolSearch, "glob": moduleapi.ToolFind, "list": moduleapi.ToolFind,
					"edit": moduleapi.ToolEdit, "patch": moduleapi.ToolEdit, "write": moduleapi.ToolWrite,
					"webfetch": moduleapi.ToolFetch, "task": moduleapi.ToolDelegate, "todowrite": moduleapi.ToolPlan,
				},
				TranscriptStores:    []string{".opencode/data/storage/", ".opencode/data/opencode.db"},
				ReservedEnv:         []string{EndpointsEnv},
				ReservedEnvPrefixes: []string{"OPENCODE_"},
			},
		},
		Paths:  moduleapi.Paths{Dashboard: []string{"/api/models/openrouter"}},
		Vessel: &moduleapi.VesselPart{},
	}
}

// validateModel refuses any provider but the native one, and any model that is neither openrouter/ nor one an
// endpoint lists.
func (m module) validateModel(id string) func(provider, model string) error {
	return func(provider, model string) error {
		if provider != "" && !moduleapi.IsNativeProvider(provider) {
			return fmt.Errorf("harness %s cannot pair with provider %q: it runs only its own openrouter/ and endpoint models",
				id, provider)
		}
		if ep, listed, ok := endpointFor(m.endpoints, model); ok {
			if !listed {
				return fmt.Errorf("%q is not a model the %s endpoint lists (modules.openrouter.providers)", model, ep.ID)
			}
			return nil
		}
		if !strings.HasPrefix(model, openrouterapi.ModelPrefix) {
			want := []string{openrouterapi.ModelPrefix}
			for _, ep := range m.endpoints {
				want = append(want, ep.ID+"/")
			}
			return fmt.Errorf("the %s harness resolves models through OpenRouter — %q needs an %s id",
				id, model, strings.Join(want, " or "))
		}
		return nil
	}
}

// keys asks for the OpenRouter key unless the vessel runs on an endpoint, or names no model while one is
// configured (the pod then falls back to it without the key).
func (m module) keys(sel moduleapi.AgentSelection, via moduleapi.SpawnVia) []moduleapi.AgentKey {
	if _, _, ok := endpointFor(m.endpoints, sel.Model); ok || (sel.Model == "" && len(m.endpoints) > 0) {
		return nil
	}
	return openrouterapi.Keys(sel, via)
}

func (m module) Provision(_ context.Context, h moduleapi.Host) error {
	if m.endpointsErr != nil {
		return m.endpointsErr
	}
	h.Agents().Keys(m.keys)
	h.Vessels().OnCreate(func(c *moduleapi.VesselCreate) { c.Keys = append(c.Keys, openrouterapi.KeyKind) })
	l := logins{cluster: h.Cluster(), keys: h.PersonCredentials(), users: h.Users(), endpoints: m.endpoints}
	h.Sessions().Logins(l.read)
	d := dashboard{catalog: m.catalog(), endpoints: m.endpoints, log: h.Logger()}
	h.Dashboard().HandleFunc("/api/models/openrouter", d.HandleOpenRouterModels)
	return nil
}

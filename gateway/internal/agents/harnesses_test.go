package agents

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/RapidataAI/poseidon-core/pkg/harness"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
)

// TestHarnessDescriptors drives modules' descriptors from their manifests through every lookup.
func TestHarnessDescriptors(t *testing.T) {
	acmeIDs := moduleapi.AgentIDs{Providers: []string{"acme"}, Harnesses: []string{"acme-cli"}, ModelPrefixes: []string{"acme/"}}
	acme := moduleapi.Harness{
		ID: "acme-cli", DefaultModel: "acme/one", DefaultProvider: "acme", Providers: []string{"acme"},
		Adapter: harness.Pane(harness.PaneSpec{Name: "acme-cli", Fork: func(harness.Delivery) string { return "" }}),
		ValidateModel: func(_, model string) error {
			if !strings.HasPrefix(model, "acme/") {
				return errors.New("acme runs only acme/ models")
			}
			return nil
		},
		ExclusiveModelPrefix: "acme/",
		ToolKinds:            map[string]string{"run": moduleapi.ToolShell, "bash": moduleapi.ToolRead},
		TranscriptStores:     []string{".acme/sessions/"},
		ReservedEnvPrefixes:  []string{"ACME_"}, UserOnlySecrets: []string{"ACME_LOGIN_JSON"},
	}
	manifest := func(edit func(*moduleapi.Harness)) error {
		h := acme
		edit(&h)
		return moduleapi.Manifest{ID: "acme", Title: "Acme", Owners: []string{"@acme"}, Agents: acmeIDs,
			Harnesses: []moduleapi.Harness{h}}.Validate()
	}
	// beta is a native-provider harness that runs only its own beta/ models.
	betaIDs := moduleapi.AgentIDs{Harnesses: []string{"beta"}, ModelPrefixes: []string{"beta/"}}
	beta := moduleapi.Harness{
		ID: "beta", DefaultModel: "beta/one", DefaultProvider: moduleapi.NativeProvider,
		Providers: []string{moduleapi.NativeProvider}, Adapter: harness.Pane(harness.PaneSpec{Name: "beta"}),
		ValidateModel: func(_, model string) error {
			if !strings.HasPrefix(model, "beta/") {
				return fmt.Errorf("the beta harness runs only beta/ models — %q is not one", model)
			}
			return nil
		},
		ToolKinds:           map[string]string{"bash": moduleapi.ToolShell},
		TranscriptStores:    []string{".beta/"},
		ReservedEnvPrefixes: []string{"BETA_"}, UserOnlySecrets: []string{"BETA_AUTH_JSON"},
	}
	Describe("acme", acmeIDs, []moduleapi.Harness{acme})
	Describe("beta", betaIDs, []moduleapi.Harness{beta})
	t.Cleanup(func() {
		Describe("acme", moduleapi.AgentIDs{}, nil)
		Describe("beta", moduleapi.AgentIDs{}, nil)
	})
	errText := func(err error) string {
		if err == nil {
			return "<nil>"
		}
		return err.Error()
	}
	defaults := func(h string) []string {
		h, p, m := DefaultAgent(h)
		return []string{h, p, m}
	}
	const native = moduleapi.NativeProvider
	resolve := func(h, p string, named bool) string {
		got, err := ResolveProvider(h, p, named)
		return got + "|" + errText(err)
	}
	for _, tc := range []struct{ name, got, want string }{
		{"a valid descriptor", errText(manifest(func(*moduleapi.Harness) {})), "<nil>"},
		{"a missing or misnamed adapter", errText(manifest(func(h *moduleapi.Harness) { h.Adapter = nil })) + " " +
			errText(manifest(func(h *moduleapi.Harness) { h.Adapter = harness.Pane(harness.PaneSpec{Name: "beta"}) })),
			"module acme: harness acme-cli: want an Adapter named acme-cli module acme: harness acme-cli: want an Adapter named acme-cli"},
		{"an id Agents does not list", errText(manifest(func(h *moduleapi.Harness) { h.ID = "other" })),
			`module acme: harness "other" is described but not in Agents.Harnesses`},
		{"a default provider it does not pair with", errText(manifest(func(h *moduleapi.Harness) { h.DefaultProvider = "x" })),
			`module acme: harness acme-cli: default provider "x" is not one of its providers`},
		{"a default model it refuses", errText(manifest(func(h *moduleapi.Harness) { h.DefaultModel = "other-1" })),
			"module acme: harness acme-cli refuses its own default model: acme runs only acme/ models"},
		{"an unknown tool kind", errText(manifest(func(h *moduleapi.Harness) { h.ToolKinds = map[string]string{"run": "x"} })),
			`module acme: harness acme-cli: tool "run" maps to "x": want a lower-case name and a Tool* kind`},
		{"a store outside DATA_DIR", errText(manifest(func(h *moduleapi.Harness) { h.TranscriptStores = []string{"../x"} })),
			`module acme: harness acme-cli: transcript store "../x" must sit below DATA_DIR`},
		{"a store that is DATA_DIR itself", errText(manifest(func(h *moduleapi.Harness) { h.TranscriptStores = []string{"./"} })),
			`module acme: harness acme-cli: transcript store "./" must sit below DATA_DIR`},

		{"caps are the adapter's", fmt.Sprint(Forks("acme-cli"), Rewinds("acme-cli"), Forks("beta"), Forks("acme-gone"), Forks("")),
			"true false false false false"},
		{"its own tool name first", ToolKind("acme-cli", "Bash") + "," + ToolKind("beta", "Bash") + "," + ToolKind("", "run"), "read,shell,shell"},
		{"reserved env is every harness's", fmt.Sprint(ReservedEnv("acme_token"), ReservedEnv("BETA_X"), ReservedEnv("ACMEX")), "true true false"},
		{"user-only secrets are every harness's", fmt.Sprint(UserOnlySecret("acme_login_json"), UserOnlySecret("BETA_AUTH_JSON"), UserOnlySecret("X")), "true true false"},
		{"whole forks carry every store", strings.Join(TranscriptStores(), " "), ".acme/sessions/ .beta/"},

		{"an unnamed provider takes the harness's", resolve("acme-cli", native, false) + " " + resolve("beta", "", false),
			"acme|<nil> " + native + "|<nil>"},
		{"an undescribed harness stores no provider", resolve("", "", false) + " " + resolve("acme-gone", "acme", false), "|<nil> |<nil>"},
		{"a named provider the harness refuses", resolve("beta", "acme", true), `|harness beta cannot pair with provider "acme"`},
		{"an undescribed harness names the provider's", resolve("acme-gone", "acme", true) + " " + resolve("acme-gone", native, true),
			`|harness acme-gone cannot pair with provider "acme": only harness acme-cli runs on provider acme |<nil>`},
		{"a provider's harness, else none", ProviderHarness("acme") + " " + ProviderHarness("nobody") + "|" +
			resolve("acme-gone", "nobody", true), `acme-cli |` +
			`|harness acme-gone cannot pair with provider "nobody": no described harness runs on it`},
		{"empty providers pair with the native provider alone", func() string {
			got, err := moduleapi.Harness{ID: "x", Providers: []string{}}.ResolveProvider("acme", false)
			return got + "|" + errText(err)
		}(), "|<nil>"},
		{"a model the harness refuses", errText(ValidateModel("beta", native, "")), `the beta harness runs only beta/ models — "" is not one`},
		{"a model another harness runs alone", errText(ValidateModel("acme-gone", native, "acme/one")),
			`a acme/ model runs only in the acme-cli harness — pick it for "acme/one"`},
		{"defaults", strings.Join(slices.Concat(defaults("acme-cli"), defaults("beta")), " "),
			"acme-cli acme acme/one beta " + native + " beta/one"},
		{"a model family's provider", ModelProvider("acme/two") + " " + ModelProvider("beta/two") + " " + ModelProvider("other"),
			"acme " + native + " " + native},
	} {
		if tc.got != tc.want {
			t.Errorf("%s: got %q, want %q", tc.name, tc.got, tc.want)
		}
	}
}

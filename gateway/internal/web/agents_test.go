package web

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"sigs.k8s.io/controller-runtime/pkg/client"

	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"
	"github.com/RapidataAI/poseidon-core/gateway/internal/agents"
	"github.com/RapidataAI/poseidon-core/gateway/internal/agents/agentstest"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
	"github.com/RapidataAI/poseidon-core/pkg/openrouterapi"
)

// A session naming what a switched-off module brings is refused by the module's id, one naming
// what nobody brings as invalid, and a session on a serving module's harness is untouched.
func TestCreateSessionAsksTheAgentRegistry(t *testing.T) {
	h := newTestHandler(t)
	reg := agents.New()
	if err := reg.Declare(agentstest.RelayModule, agentstest.RelayIDs, func() agents.State { return agents.Disabled }); err != nil {
		t.Fatal(err)
	}
	agentstest.Declare(t, reg, h.userCreds)
	h.agents = reg

	for name, c := range map[string]struct {
		body, errCode string
	}{
		"relay harness": {`{"prompt":"x","harness":"relay"}`, "module_disabled"},
		"relay model":   {`{"prompt":"x","model":"relay-sol","provider":"relay","harness":"relay"}`, "module_disabled"},
		"nobody's":      {`{"prompt":"x","harness":"nobody-cli"}`, "invalid_harness"},
	} {
		_, code, body := doCreateRequest(t, h, c.body)
		if code != http.StatusBadRequest || !strings.Contains(body, `"error":"`+c.errCode+`"`) {
			t.Errorf("%s: %d %s, want 400 %s", name, code, body, c.errCode)
		}
		if c.errCode == "module_disabled" && !strings.Contains(body, "the relay module") {
			t.Errorf("%s: %s does not name the module", name, body)
		}
	}
	if _, code, body := doCreateRequest(t, h, `{"prompt":"x"}`); code != http.StatusCreated {
		t.Fatalf("a pane session: %d %s", code, body)
	}
}

// A module's keys hook decides what a vessel on its agent mounts and how a missing key is refused.
func TestCreateSessionMountsAModulesKey(t *testing.T) {
	h := newTestHandler(t)
	reg := agents.New()
	ids := moduleapi.AgentIDs{Harnesses: []string{routerHarness}, ModelPrefixes: []string{"openrouter/"}}
	if err := reg.Declare("openrouter", ids, func() agents.State { return agents.Serving }); err != nil {
		t.Fatal(err)
	}
	if err := reg.AddKeys("openrouter", func(moduleapi.AgentSelection, moduleapi.SpawnVia) []moduleapi.AgentKey {
		return []moduleapi.AgentKey{{Kind: "openrouter", Label: "OpenRouter", Missing: &moduleapi.SpawnError{
			Status: http.StatusPreconditionRequired, Code: "needs_openrouter_key", Message: "add a key"}}}
	}); err != nil {
		t.Fatal(err)
	}
	h.agents = reg

	body := `{"prompt":"x","harness":"router-cli","model":"openrouter/z-ai/glm-5.3"}`
	if _, code, got := doCreateRequest(t, h, body); code != http.StatusPreconditionRequired ||
		strings.TrimSpace(got) != `{"error":"needs_openrouter_key","message":"add a key"}` {
		t.Fatalf("without a key: %d %s", code, got)
	}
	if err := h.userCreds.Set(context.Background(), testUserID(testUserEmail),
		openrouterapi.KeyKind, "sk-or-v1-0123456789abcdef0123456789abcdef"); err != nil {
		t.Fatal(err)
	}
	resp, code, got := doCreateRequest(t, h, body)
	if code != http.StatusCreated {
		t.Fatalf("with a key: %d %s", code, got)
	}
	var v poseidonv1alpha1.Vessel
	if err := h.k8s.Get(httptest.NewRequest("", "/", nil).Context(),
		client.ObjectKey{Namespace: "poseidon", Name: resp.Name}, &v); err != nil {
		t.Fatal(err)
	}
	mounted := false
	for _, ref := range v.Spec.CredentialRefs {
		mounted = mounted || ref.EnvMapping[openrouterapi.KeyEnv] == openrouterapi.KeyEnv
	}
	if !mounted {
		t.Errorf("credential refs %+v mount no OpenRouter key", v.Spec.CredentialRefs)
	}
}

// The module check reads the model the vessel is written with, so padding cannot slip past it.
func TestCreateSessionChecksTheTrimmedModel(t *testing.T) {
	body := `{"prompt":"x","model":" openrouter/z-ai/glm-5.3"}`
	ids := moduleapi.AgentIDs{Harnesses: []string{routerHarness}, ModelPrefixes: []string{"openrouter/"}}

	off := newTestHandler(t)
	reg := agents.New()
	if err := reg.Declare("openrouter", ids, func() agents.State { return agents.Disabled }); err != nil {
		t.Fatal(err)
	}
	agentstest.Declare(t, reg, off.userCreds)
	off.agents = reg
	if _, code, got := doCreateRequest(t, off, body); code != http.StatusBadRequest ||
		!strings.Contains(got, `"error":"module_disabled"`) {
		t.Errorf("module off: %d %s, want 400 module_disabled", code, got)
	}

	on := newTestHandler(t)
	on.agents = openRouterAgents(t)
	agentstest.Declare(t, on.agents, on.userCreds)
	if _, code, got := doCreateRequest(t, on, body); code != http.StatusPreconditionRequired ||
		!strings.Contains(got, `"error":"needs_openrouter_key"`) {
		t.Errorf("module on, no key: %d %s, want 428 needs_openrouter_key", code, got)
	}
}

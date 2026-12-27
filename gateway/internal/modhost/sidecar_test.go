package modhost

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/RapidataAI/poseidon-core/pkg/moduleapi/moduletest"

	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
)

func runnerAuth(r *http.Request) (moduleapi.SidecarCaller, error) {
	if r.Header.Get("Authorization") == "Bearer runner-token" {
		return moduleapi.SidecarCaller{Vessel: "session-x"}, nil
	}
	return moduleapi.SidecarCaller{}, errors.New("invalid token")
}

func runnerModule(paths []string, register func(h moduleapi.Host)) fakeModule {
	return fakeModule{man: manifest("runs-x", moduleapi.Paths{Sidecar: paths}),
		provision: func(h moduleapi.Host) error { register(h); return nil }}
}

// A sidecar route is reached only through the module's own authenticator: core's agent,
// dashboard and CLI auth never run in front of it, so an agent token is refused there.
func TestSidecarRoutesGetOnlyTheirOwnAuth(t *testing.T) {
	m := runnerModule([]string{"/runner"}, func(h moduleapi.Host) {
		h.Sidecar(runnerAuth).HandleFunc("/runner/claim", echoViewer)
	})
	h, err := newListed(Config{Modules: []moduleapi.Module{m}, Log: quiet})
	if err != nil {
		t.Fatal(err)
	}
	h.Provision(context.Background(), Services{Authz: moduletest.AllowAll{}})
	var coreAuthRan atomic.Int32
	admitAll := func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			coreAuthRan.Add(1)
			next.ServeHTTP(w, r)
		})
	}
	mux := http.NewServeMux()
	h.Mount(mux, Surfaces{Dashboard: admitAll, Agent: admitAll})

	if w := serve(mux, "POST", "/runner/claim", map[string]string{"Authorization": "Bearer agent-token"}); w.Code != http.StatusUnauthorized ||
		strings.TrimSpace(w.Body.String()) != "invalid token" {
		t.Fatalf("agent token on the sidecar surface = %d %q, want 401 from the module's auth", w.Code, w.Body)
	}
	if w := serve(mux, "POST", "/runner/claim", nil); w.Code != http.StatusUnauthorized {
		t.Fatalf("no token = %d, want 401", w.Code)
	}
	w := serve(mux, "POST", "/runner/claim", map[string]string{"Authorization": "Bearer runner-token"})
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"Surface":"sidecar"`) ||
		!strings.Contains(w.Body.String(), `"Vessel":"session-x"`) {
		t.Fatalf("runner token = %d %s", w.Code, w.Body)
	}
	if n := coreAuthRan.Load(); n != 0 {
		t.Fatalf("core auth ran %d times in front of a sidecar route", n)
	}
}

func TestSidecarModuleStubsAndMistakes(t *testing.T) {
	ok := func(h moduleapi.Host) { h.Sidecar(runnerAuth).HandleFunc("/runner/claim", echoViewer) }
	_, mux, _ := boot(t, map[string]string{unlisted: "runs-x"}, runnerModule([]string{"/runner"}, ok))
	if w := serve(mux, "POST", "/runner/claim", nil); w.Code != http.StatusNotFound ||
		!strings.Contains(w.Body.String(), `"module_disabled"`) {
		t.Fatalf("disabled = %d %s", w.Code, w.Body)
	}
	for name, register := range map[string]func(h moduleapi.Host){
		"no authenticator":  func(h moduleapi.Host) { h.Sidecar(nil).HandleFunc("/runner/claim", echoViewer) },
		"outside its paths": func(h moduleapi.Host) { h.Sidecar(runnerAuth).HandleFunc("/runnerx/claim", echoViewer) },
		"on the agent surface": func(h moduleapi.Host) {
			h.Agent().Handle("/runner/claim", http.HandlerFunc(echoViewer), moduleapi.Quiet("x"))
		},
	} {
		_, mux, _ := boot(t, nil, runnerModule([]string{"/runner"}, register))
		if w := serve(mux, "POST", "/runner/claim", map[string]string{"Authorization": "Bearer runner-token"}); w.Code != http.StatusServiceUnavailable {
			t.Errorf("%s: = %d %s, want the failed module's 503", name, w.Code, w.Body)
		}
	}
}

// Each module gets the vault scoped to its own id; with none configured every call refuses.
func TestModuleVaultIsScopedToTheModule(t *testing.T) {
	var got moduleapi.SecretVault
	m := fakeModule{man: manifest("vault-x", moduleapi.Paths{}), provision: func(h moduleapi.Host) error {
		got = h.Vault()
		return nil
	}}
	h, err := newListed(Config{Modules: []moduleapi.Module{m}, Log: quiet})
	if err != nil {
		t.Fatal(err)
	}
	var scopes []string
	h.Provision(context.Background(), Services{Vault: func(module string) moduleapi.SecretVault {
		scopes = append(scopes, module)
		return noVault{}
	}})
	if len(scopes) != 1 || scopes[0] != "vault-x" || got == nil {
		t.Fatalf("vault scopes = %v", scopes)
	}
	h2, _ := newListed(Config{Modules: []moduleapi.Module{m}, Log: quiet})
	h2.Provision(context.Background(), Services{Authz: moduletest.AllowAll{}})
	if _, _, err := got.Get(context.Background(), "k", "a@example.com"); !errors.Is(err, errNoVault) {
		t.Fatalf("an unconfigured vault = %v", err)
	}
}

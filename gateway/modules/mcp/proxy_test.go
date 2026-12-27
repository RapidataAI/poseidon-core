package mcp

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/RapidataAI/poseidon-core/gateway/modules/mcp/mcpgrant"
	"github.com/RapidataAI/poseidon-core/pkg/mcpspec"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi/moduletest"
	"github.com/RapidataAI/poseidon-core/pkg/sharedpolicy"
)

// acmeMCP is a hosted MCP server that publishes its OAuth metadata, registers clients
// dynamically and answers tools/list only with the access token it issued.
func acmeMCP(t *testing.T) *httptest.Server {
	t.Helper()
	var srv *httptest.Server
	mux := http.NewServeMux()
	mux.HandleFunc("/.well-known/oauth-protected-resource/mcp", func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"resource": srv.URL + "/mcp", "authorization_servers": []string{srv.URL}})
	})
	mux.HandleFunc("/.well-known/oauth-authorization-server", func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"issuer": srv.URL, "authorization_endpoint": srv.URL + "/authorize",
			"token_endpoint": srv.URL + "/token", "registration_endpoint": srv.URL + "/register"})
	})
	mux.HandleFunc("/register", func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]string{"client_id": "dcr-client"})
	})
	mux.HandleFunc("/token", func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		if r.PostForm.Get("code") != "consented" || r.PostForm.Get("client_id") != "dcr-client" ||
			r.PostForm.Get("code_verifier") == "" || r.PostForm.Get("resource") != srv.URL+"/mcp" {
			http.Error(w, `{"error":"invalid_grant"}`, http.StatusBadRequest)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"access_token": "acmemcp-at", "refresh_token": "acmemcp-rt", "expires_in": 3600})
	})
	mux.HandleFunc("/mcp", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer acmemcp-at" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		body, _ := io.ReadAll(r.Body)
		var req struct {
			ID json.RawMessage `json:"id"`
		}
		_ = json.Unmarshal(body, &req)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"jsonrpc":"2.0","id":` + string(req.ID) + `,"result":{"tools":[{"name":"get_workouts"},{"name":"log_workout"}]}}`))
	})
	srv = httptest.NewTLSServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

type staticServers map[string]mcpspec.Server

func (s staticServers) ForVessel(context.Context, string) (map[string]mcpspec.Server, bool, error) {
	return s, true, nil
}
func (s staticServers) ForUser(context.Context, string) (map[string]mcpspec.Server, error) {
	return s, nil
}

// A personal pack's `auth: oauth` file with nothing but a url: Connect discovers, registers and
// stores the grant, and the vessel's proxy then serves the server's tools as its owner.
func TestAcmeMCPEndToEnd(t *testing.T) {
	up := acmeMCP(t)
	spec, err := mcpspec.Parse("acmemcp", []byte("url: "+up.URL+"/mcp\nauth: oauth\ntitle: Acme MCP\n"))
	if err != nil {
		t.Fatal(err)
	}
	servers := staticServers{"acmemcp": spec}
	reg := &mcpgrant.Registry{Vault: &moduletest.Vault{},
		RedirectURL: "https://poseidon.test/auth/mcp/callback", HTTP: up.Client(), Discover: &mcpgrant.Discoverer{HTTP: up.Client()}}
	conns := &mcpgrant.Connections{Registry: reg, Servers: servers}
	jordan := moduleapi.Viewer{UserID: "jordan@example.com", Email: "jordan@example.com", Surface: moduleapi.SurfacePage}
	as := func(r *http.Request) *http.Request { return r.WithContext(moduleapi.WithViewer(r.Context(), jordan)) }

	w := httptest.NewRecorder()
	conns.HandleConnect(w, as(httptest.NewRequest(http.MethodGet, "/api/connections/acmemcp/connect?return=%2Fchat%2Fcht_1", nil)))
	if w.Code != http.StatusFound || !strings.HasPrefix(w.Header().Get("Location"), up.URL+"/authorize?") {
		t.Fatalf("connect = %d %s", w.Code, w.Header().Get("Location"))
	}
	authz, _ := url.Parse(w.Header().Get("Location"))
	if authz.Query().Get("client_id") != "dcr-client" || authz.Query().Get("resource") != up.URL+"/mcp" {
		t.Errorf("authorize query = %v", authz.Query())
	}
	cookie := w.Result().Cookies()[0]

	cb := httptest.NewRequest(http.MethodGet, "/auth/mcp/callback?code=consented&state="+authz.Query().Get("state"), nil)
	cb.AddCookie(cookie)
	w = httptest.NewRecorder()
	conns.HandleCallback(w, as(cb))
	if loc := w.Header().Get("Location"); loc != "/chat/cht_1" {
		t.Fatalf("callback settled at %q; want back in the chat it was connected from", loc)
	}

	w = httptest.NewRecorder()
	conns.HandleList(w, as(httptest.NewRequest(http.MethodGet, "/api/connections", nil)))
	var rows []mcpgrant.Connection
	_ = json.Unmarshal(w.Body.Bytes(), &rows)
	if len(rows) != 1 || !rows[0].Connected || rows[0].Title != "Acme MCP" {
		t.Fatalf("list = %s", w.Body)
	}

	proxy := &MCPProxy{Servers: servers, Grants: reg, Authors: authorsOf(&fakeMailChats{}), HTTP: up.Client()}
	v := mailVessel("jordan@example.com")
	req := httptest.NewRequest(http.MethodPost, "/agent/mcp/acmemcp", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`))
	req = req.WithContext(moduleapi.WithViewer(req.Context(), v))
	w = httptest.NewRecorder()
	proxy.ServeHTTP(w, req)
	if !strings.Contains(w.Body.String(), "log_workout") {
		t.Fatalf("tools/list through the proxy = %d %s", w.Code, w.Body)
	}

	other := mailVessel("ana@example.com")
	req = httptest.NewRequest(http.MethodPost, "/agent/mcp/acmemcp", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`))
	req = req.WithContext(moduleapi.WithViewer(req.Context(), other))
	w = httptest.NewRecorder()
	proxy.ServeHTTP(w, req)
	if strings.Contains(w.Body.String(), "get_workouts") {
		t.Errorf("another owner's vessel saw Jordan's tools: %s", w.Body)
	}

	sharedOff := v
	sharedOff.SharedPolicy = sharedpolicy.ForTestShared()
	sharedOn := v
	sharedOn.SharedPolicy = sharedpolicy.ForTestShared("mcp:acmemcp")
	for _, path := range []string{"/agent/mcp/acmemcp", "/agent/mcp/unknown/x"} {
		req = httptest.NewRequest(http.MethodPost, path, strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`))
		w = httptest.NewRecorder()
		proxy.ServeHTTP(w, req.WithContext(moduleapi.WithViewer(req.Context(), sharedOff)))
		if w.Code != http.StatusForbidden {
			t.Errorf("%s from a shared session with the server off = %d %s; want 403 before any lookup", path, w.Code, w.Body)
		}
	}
	for vessel, want := range map[moduleapi.Viewer]string{
		v: `{"connected":{"acmemcp":"20`, other: `{"connected":{}}`,
		sharedOff: `{"connected":{}}`, sharedOn: `{"connected":{"acmemcp":"20`,
	} {
		req = httptest.NewRequest(http.MethodGet, "/agent/mcp/", nil)
		w = httptest.NewRecorder()
		proxy.ServeHTTP(w, req.WithContext(moduleapi.WithViewer(req.Context(), vessel)))
		if !strings.HasPrefix(w.Body.String(), want) {
			t.Errorf("connected list for %s = %d %s; want %s…", vessel.VesselOwnerEmail, w.Code, w.Body, want)
		}
	}
}

// Settings lists every server in the viewer's packs; a key-based one says which vars are set.
func TestConnectionsListsKeyServers(t *testing.T) {
	sentry, _ := mcpspec.Parse("sentry", []byte("command: sentry-mcp\nrequires: [SENTRY_AUTH_TOKEN]\n"))
	acmeDocs, _ := mcpspec.Parse("acme-docs", []byte("url: https://mcp.acme-docs.example/mcp\nrequires: [ACME_DOCS_API_KEY]\n"))
	example, _ := mcpspec.Parse("Example", []byte("url: https://mcp.example.com/mcp\n"))
	sentry.Pack, acmeDocs.Pack, example.Pack = "org/acme", "org/acme", "org/acme"
	conns := &mcpgrant.Connections{Registry: &mcpgrant.Registry{}, Servers: staticServers{"sentry": sentry, "acme-docs": acmeDocs, "Example": example},
		Secrets: moduletest.SecretNames{"ana@example.com": {"SENTRY_AUTH_TOKEN"}}}
	req := httptest.NewRequest(http.MethodGet, "/api/connections", nil)
	req = req.WithContext(moduleapi.WithViewer(req.Context(), moduleapi.Viewer{UserID: "ana@example.com", Email: "ana@example.com"}))
	w := httptest.NewRecorder()
	conns.HandleList(w, req)
	var rows []mcpgrant.Connection
	if err := json.Unmarshal(w.Body.Bytes(), &rows); err != nil || len(rows) != 3 {
		t.Fatalf("list = %d %s", w.Code, w.Body)
	}
	got := map[string]mcpgrant.Connection{}
	for _, r := range rows {
		got[r.ID] = r
	}
	if r := got["sentry"]; r.Auth != "key" || r.Pack != "org/acme" || len(r.Requires) != 1 || !r.Requires[0].Set {
		t.Errorf("sentry = %+v", r)
	}
	if r := got["acme-docs"]; r.Auth != "key" || r.Requires[0].Set {
		t.Errorf("acme-docs = %+v; want its key reported missing", r)
	}
	if r := got["Example"]; r.Auth != "none" || !r.Available {
		t.Errorf("Example = %+v", r)
	}
	if strings.Contains(w.Body.String(), `"x"`) {
		t.Error("the list must never carry a secret value")
	}
}

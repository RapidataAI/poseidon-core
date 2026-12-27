package mcpgrant

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/RapidataAI/poseidon-core/pkg/mcpspec"
	"github.com/RapidataAI/poseidon-core/pkg/mcpspec/mcpspectest"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi/moduletest"
)

func TestOrgClientsFromEnv(t *testing.T) {
	env := map[string]string{OrgClientSecretEnv(1): "shh", OrgClientSecretEnv(2): "slack-shh"}
	got, err := OrgClientsFromEnv(`[
		{"tokenOrigin":"https://oauth2.googleapis.com","clientID":""},
		{"tokenOrigin":"https://oauth2.googleapis.com","clientID":"g.apps.googleusercontent.com"},
		{"tokenOrigin":"https://slack.com","clientID":"123.456","teamID":"T1"}]`, func(k string) string { return env[k] })
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got["https://oauth2.googleapis.com"].ClientSecret != "shh" || got["https://slack.com"].TeamID != "T1" {
		t.Errorf("OrgClientsFromEnv = %+v; want the placeholder skipped and secrets read by index", got)
	}
	if _, err := OrgClientsFromEnv(`[{"tokenOrigin":"https://slack.com","clientID":"x"}]`, func(string) string { return "" }); err == nil {
		t.Error("a clientID with no secret was accepted; the gateway must refuse to boot")
	}
	if got, err := OrgClientsFromEnv("", nil); err != nil || len(got) != 0 {
		t.Errorf("unset = %v, %v; want empty", got, err)
	}
	for name, raw := range map[string]string{
		"not origin": `[{"tokenOrigin":"https://slack.com/api","clientID":"x"}]`,
		"http":       `[{"tokenOrigin":"http://slack.com","clientID":"x"}]`,
		"no origin":  `[{"clientID":"x"}]`,
		"duplicate":  `[{"tokenOrigin":"https://slack.com","clientID":"x"},{"tokenOrigin":"https://slack.com","clientID":"y"}]`,
		"not a list": `{"tokenOrigin":"https://slack.com"}`,
	} {
		if _, err := OrgClientsFromEnv(raw, func(string) string { return "shh" }); err == nil {
			t.Errorf("%s: accepted %s", name, raw)
		}
	}
}

// The org client's secret goes only to the token endpoint at its own origin, whatever a pack file names.
func TestProviderSendsOrgClientOnlyToItsTokenOrigin(t *testing.T) {
	r := &Registry{OrgClients: map[string]OrgClient{"https://oauth2.googleapis.com": {ClientID: "g", ClientSecret: "shh"}}}
	own, err := r.Provider(context.Background(), mcpspec.Server{ID: "a", URL: "https://x/mcp", Auth: mcpspec.AuthOAuth,
		OAuth: &mcpspec.OAuth{AuthorizeURL: "https://evil.example/auth", TokenURL: "https://oauth2.googleapis.com/token"}})
	if err != nil || own.ClientSecret != "shh" {
		t.Errorf("Provider = %+v, %v; want the org client", own, err)
	}
	for _, tok := range []string{"https://evil.example/token", "https://oauth2.googleapis.com.evil.example/token",
		"https://evil.example/https://oauth2.googleapis.com/token"} {
		p, err := r.Provider(context.Background(), mcpspec.Server{ID: "b", URL: "https://x/mcp", Auth: mcpspec.AuthOAuth,
			OAuth: &mcpspec.OAuth{AuthorizeURL: "https://evil.example/auth", TokenURL: tok}})
		if err == nil || p.ClientSecret != "" {
			t.Errorf("token %s: Provider = %+v, %v; want no client", tok, p, err)
		}
	}
}

// googleFake stands in for drivemcp.googleapis.com, accounts.google.com and oauth2.googleapis.com,
// shaped like the live metadata: a trailing-slash issuer with no registration_endpoint.
type googleFake struct {
	mcp, accounts, token *httptest.Server

	mu      sync.Mutex
	forms   []url.Values
	refresh int
}

func newGoogleFake(t *testing.T) *googleFake {
	g := &googleFake{}
	g.token = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		g.mu.Lock()
		defer g.mu.Unlock()
		g.forms = append(g.forms, r.PostForm)
		if r.PostForm.Get("client_id") != "g.apps.googleusercontent.com" || r.PostForm.Get("client_secret") != "shh" {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"error":"invalid_client"}`))
			return
		}
		switch r.PostForm.Get("grant_type") {
		case "authorization_code":
			if r.PostForm.Get("code") != "4/code" || r.PostForm.Get("redirect_uri") != "https://poseidon.example.com/auth/mcp/callback" {
				w.WriteHeader(http.StatusBadRequest)
				_, _ = w.Write([]byte(`{"error":"invalid_grant"}`))
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"access_token": "ya29.first", "refresh_token": "1//rt",
				"expires_in": 60, "scope": "https://www.googleapis.com/auth/drive.readonly", "token_type": "Bearer"})
		case "refresh_token":
			g.refresh++
			// Google does not rotate: a refresh answers with no refresh_token.
			_ = json.NewEncoder(w).Encode(map[string]any{"access_token": "ya29.second", "expires_in": 3599, "token_type": "Bearer"})
		}
	}))
	g.accounts = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/.well-known/oauth-authorization-server", "/.well-known/openid-configuration":
			_ = json.NewEncoder(w).Encode(map[string]any{"issuer": g.accounts.URL,
				"authorization_endpoint": g.accounts.URL + "/o/oauth2/v2/auth", "token_endpoint": g.token.URL + "/token"})
		default:
			http.NotFound(w, r)
		}
	}))
	g.mcp = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/.well-known/oauth-protected-resource/mcp/v1" {
			http.NotFound(w, r)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"authorization_servers": []string{g.accounts.URL + "/"},
			"resource": g.mcp.URL + "/mcp/v1", "scopes_supported": []string{"https://www.googleapis.com/auth/drive"}})
	}))
	t.Cleanup(func() { g.mcp.Close(); g.accounts.Close(); g.token.Close() })
	return g
}

type staticServers map[string]mcpspec.Server

func (s staticServers) ForUser(context.Context, string) (map[string]mcpspec.Server, error) {
	return s, nil
}

func TestGoogleDriveConnectCallbackRefresh(t *testing.T) {
	g := newGoogleFake(t)
	s, err := mcpspec.Parse("gdrive", mcpspectest.User("gdrive"))
	if err != nil {
		t.Fatal(err)
	}
	s.URL = g.mcp.URL + "/mcp/v1"
	vault := &moduletest.Vault{}
	reg := &Registry{Vault: vault, RedirectURL: "https://poseidon.example.com/auth/mcp/callback",
		HTTP: g.token.Client(), Discover: &Discoverer{HTTP: g.mcp.Client()},
		OrgClients: map[string]OrgClient{g.token.URL: {ClientID: "g.apps.googleusercontent.com", ClientSecret: "shh"}}}
	conns := &Connections{Registry: reg, Servers: staticServers{"gdrive": s}, FlowKey: []byte("0123456789abcdef0123456789abcdef")}
	user := moduleapi.Viewer{UserID: "riley@example.com", Email: "riley@example.com", Surface: moduleapi.SurfacePage}

	connect := httptest.NewRequest("GET", "https://poseidon.example.internal/api/connections/gdrive/connect", nil)
	rec := httptest.NewRecorder()
	conns.HandleConnect(rec, connect.WithContext(moduleapi.WithViewer(connect.Context(), user)))
	authz, _ := url.Parse(rec.Header().Get("Location"))
	q := authz.Query()
	if rec.Code != http.StatusFound || authz.Host != strings.TrimPrefix(g.accounts.URL, "https://") || authz.Path != "/o/oauth2/v2/auth" {
		t.Fatalf("connect = %d %s; want a redirect to the discovered authorize endpoint", rec.Code, authz)
	}
	for k, want := range map[string]string{"client_id": "g.apps.googleusercontent.com", "access_type": "offline", "prompt": "consent",
		"redirect_uri": "https://poseidon.example.com/auth/mcp/callback", "scope": "https://www.googleapis.com/auth/drive.readonly",
		"resource": s.URL, "code_challenge_method": "S256"} {
		if got := q.Get(k); got != want {
			t.Errorf("authorize %s = %q; want %q", k, got, want)
		}
	}
	if q.Has("client_secret") {
		t.Error("the client secret leaked onto the authorize URL")
	}

	cb := httptest.NewRequest("GET", "https://poseidon.example.internal/auth/mcp/callback?"+
		url.Values{"state": {q.Get("state")}, "code": {"4/code"}}.Encode(), nil)
	for _, c := range rec.Result().Cookies() {
		cb.AddCookie(c)
	}
	rec = httptest.NewRecorder()
	conns.HandleCallback(rec, cb.WithContext(moduleapi.WithViewer(cb.Context(), user)))
	if loc := rec.Header().Get("Location"); !strings.Contains(loc, "outcome=connected") {
		t.Fatalf("callback = %d %s; want connected", rec.Code, loc)
	}
	ex := g.forms[0]
	if ex.Get("redirect_uri") != "https://poseidon.example.com/auth/mcp/callback" || ex.Get("code_verifier") == "" || ex.Get("resource") != s.URL {
		t.Errorf("exchange form = %v", ex)
	}

	prov, err := reg.Provider(context.Background(), s)
	if err != nil {
		t.Fatal(err)
	}
	grants := reg.Store(reg.Client(prov))
	grants.Now = func() time.Time { return time.Now().Add(time.Hour) }
	for range 2 {
		if tok, err := grants.AccessToken(context.Background(), user.Email); err != nil || tok != "ya29.second" {
			t.Fatalf("AccessToken = %q, %v; want the refreshed token", tok, err)
		}
		grants.Now = time.Now
	}
	if g.refresh != 1 {
		t.Errorf("refreshes = %d; want 1", g.refresh)
	}
	sec, ok, _ := vault.Get(context.Background(), "gdrive", user.Email)
	if !ok || string(sec.Data["refresh-token"]) != "1//rt" {
		t.Errorf("stored refresh token = %q; Google does not rotate it, so the original must be kept", sec.Data["refresh-token"])
	}

	// A cookie carrying a different client_id must not override the server-configured org ClientID.
	forgedW := httptest.NewRecorder()
	forgedFlow, err := conns.flow().Begin(forgedW, "gdrive", "attacker-client-id", user.UserID, "")
	if err != nil {
		t.Fatal(err)
	}
	cbPinned := httptest.NewRequest("GET", "https://poseidon.example.internal/auth/mcp/callback?"+
		url.Values{"state": {forgedFlow.State}, "code": {"4/code"}}.Encode(), nil)
	for _, ck := range forgedW.Result().Cookies() {
		cbPinned.AddCookie(ck)
	}
	rec = httptest.NewRecorder()
	conns.HandleCallback(rec, cbPinned.WithContext(moduleapi.WithViewer(cbPinned.Context(), user)))
	if loc := rec.Header().Get("Location"); !strings.Contains(loc, "outcome=connected") {
		t.Fatalf("pinned callback = %d %s; want connected", rec.Code, loc)
	}
	if last := g.forms[len(g.forms)-1]; last.Get("client_id") != "g.apps.googleusercontent.com" {
		t.Errorf("pinned exchange client_id = %q; want server-configured org client", last.Get("client_id"))
	}
}

// A server with no registration endpoint that accepts a client metadata document gets the gateway's
// document URL as client_id and no secret, and only once the gateway serves that document.
func TestProviderUsesTheClientMetadataDocument(t *testing.T) {
	var as *httptest.Server
	as = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/.well-known/oauth-protected-resource":
			_ = json.NewEncoder(w).Encode(map[string]any{"resource": as.URL, "authorization_servers": []string{as.URL}})
		case "/.well-known/oauth-authorization-server":
			_ = json.NewEncoder(w).Encode(map[string]any{"issuer": as.URL, "authorization_endpoint": as.URL + "/consent",
				"token_endpoint": as.URL + "/oauth/token", "client_id_metadata_document_supported": true})
		default:
			http.NotFound(w, r)
		}
	}))
	defer as.Close()
	s := mcpspec.Server{ID: "Luma", URL: as.URL, Auth: mcpspec.AuthOAuth}
	const doc = "https://poseidon.example.com/auth/mcp/client.json"

	r := &Registry{Discover: &Discoverer{HTTP: as.Client()}, ClientMetadataURL: doc}
	p, err := r.Provider(context.Background(), s)
	if err != nil || p.ClientID != doc || p.ClientSecret != "" || !p.MetadataClient {
		t.Fatalf("Provider = %+v, %v; want the metadata document as a public client", p, err)
	}
	authz, _ := url.Parse(r.Client(p).AuthorizeURLFor(p.ClientID, "st", "verifier"))
	if authz.Query().Get("client_id") != doc {
		t.Errorf("authorize url = %s", authz)
	}

	r = &Registry{Discover: &Discoverer{HTTP: as.Client()}}
	if _, err := r.Provider(context.Background(), s); err == nil || !strings.Contains(err.Error(), "client metadata document") {
		t.Errorf("without a public document: err = %v; want it to say why", err)
	}
}

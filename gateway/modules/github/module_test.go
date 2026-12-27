package github

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/RapidataAI/poseidon-core/gateway/modules/github/internal/ghclient"
	"github.com/RapidataAI/poseidon-core/gateway/modules/github/internal/ghinstall"
	"github.com/RapidataAI/poseidon-core/gateway/modules/github/internal/githubapp"
	"github.com/RapidataAI/poseidon-core/gateway/modules/github/renovate"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi/moduletest"
	"github.com/RapidataAI/poseidon-core/pkg/vcsapi"
)

func patterns(host *moduletest.Host) []string {
	var out []string
	for _, r := range host.Routes() {
		out = append(out, string(r.Surface)+" "+r.Pattern)
	}
	return out
}

func TestManifestValidAndDeclaresVCSProvider(t *testing.T) {
	m := New().Manifest()
	if err := m.Validate(); err != nil {
		t.Fatalf("Manifest.Validate: %v", err)
	}
	if !m.VCSProvider {
		t.Fatal("Manifest.VCSProvider = false, want true")
	}
	if !slices.Equal(m.LegacyCredentialKeys, []string{"GITHUB_TOKEN"}) {
		t.Fatalf("Manifest.LegacyCredentialKeys = %v, want [GITHUB_TOKEN]", m.LegacyCredentialKeys)
	}
}

func TestProvisionWithNothingConfigured(t *testing.T) {
	host := moduletest.New(t, New())
	want := []string{
		"dashboard DELETE /api/user/credentials/github",
		"page GET /api/user/credentials/github/authorize",
		"page GET /auth/github/callback",
	}
	if got := patterns(host); !slices.Equal(got, want) {
		t.Fatalf("routes %v, want %v", got, want)
	}
	if rec := host.Do(nil, http.MethodPost, "/webhook/github", ""); rec.Code != http.StatusNotFound {
		t.Fatalf("POST /webhook/github without a secret = %d, want 404", rec.Code)
	}
	prov, ok := host.Offered()[vcsapi.ServiceName].(vcsapi.Provider)
	if !ok {
		t.Fatal("vcsapi.Provider not offered on Services()")
	}
	if info := prov.Info(); info.ID != "github" || info.Host != "github.com" || info.NotConnectedCode != "github_not_connected" {
		t.Fatalf("ProviderInfo = %+v", info)
	}
	if !prov.Capabilities().CanAutoMerge || !prov.Capabilities().HasViewedState || !prov.Capabilities().HasDeployments {
		t.Fatalf("Capabilities = %+v", prov.Capabilities())
	}
	if host.PROpener() == nil {
		t.Fatal("OpenPRs not registered")
	}
	hints := host.VCSProvider().Hints(moduleapi.PRRef{Provider: "github", Repo: "o/r", Number: 7})
	if hints.ProviderName != "GitHub" || hints.Checks == "" {
		t.Fatalf("Hints = %+v", hints)
	}
	if len(host.WorkloadTokens()) != 0 {
		t.Fatalf("WorkloadTokens registered without App: %d", len(host.WorkloadTokens()))
	}

	// Credentials overlay reports hasGitHub=false, githubAppAvailable=false when unconfigured.
	st := host.CredentialStatus(moduleapi.Viewer{UserID: "alice@example.com", Email: "alice@example.com"})
	if st["hasGitHub"] != false || st["githubAppAvailable"] != false {
		t.Fatalf("CredentialStatus = %v", st)
	}
}

func TestProvisionWithWebhookSecretAndToken(t *testing.T) {
	host := moduletest.New(t, New(),
		moduletest.WithEnv("GITHUB_WEBHOOK_SECRET", "s3cret"),
		moduletest.WithEnv("GITHUB_TOKEN", "ghp_static"),
		moduletest.WithVCSProvider(&moduletest.VCSProvider{Org: "example-org"}),
	)
	got := patterns(host)
	if !slices.Contains(got, "webhook /webhook/github") {
		t.Fatalf("routes = %v, want webhook /webhook/github", got)
	}
	if rec := host.Do(nil, http.MethodPost, "/webhook/github", "{}"); rec.Code != http.StatusUnauthorized {
		t.Fatalf("unsigned delivery = %d, want 401", rec.Code)
	}
	if rec := host.Do(nil, http.MethodGet, "/webhook/github", ""); rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("GET /webhook/github = %d, want 405", rec.Code)
	}
	prov, ok := host.Offered()[vcsapi.ServiceName].(vcsapi.Provider)
	if !ok || prov.Reader() == nil || prov.CI() == nil {
		t.Fatalf("with GITHUB_TOKEN: Reader=%v CI=%v", prov.Reader(), prov.CI())
	}
	if !slices.Contains(host.Workers(), "external-pr-sweeper") {
		t.Fatalf("workers = %v, want external-pr-sweeper", host.Workers())
	}
}

func TestCredentialOverlayAndDisconnectRoute(t *testing.T) {
	host := moduletest.New(t, New())
	p := host.Offered()[vcsapi.ServiceName].(*provider)
	if err := p.people.SaveOAuth(context.Background(), "alice@example.com", githubapp.Account{ID: 7, Login: "alice"}, githubapp.Token{
		AccessToken: "ghu_1",
		ExpiresAt:   time.Now().Add(time.Hour),
	}); err != nil {
		t.Fatal(err)
	}
	viewer := moduleapi.Viewer{UserID: "alice@example.com", Email: "alice@example.com", Surface: moduleapi.SurfaceDashboard}
	st := host.CredentialStatus(viewer)
	if st["hasGitHub"] != true || st["githubLogin"] != "alice" || st["githubSource"] != "oauth" {
		t.Fatalf("CredentialStatus = %v", st)
	}
	rec := host.Do(&viewer, http.MethodDelete, "/api/user/credentials/github", "")
	if rec.Code != http.StatusNoContent {
		t.Fatalf("DELETE /api/user/credentials/github = %d %s", rec.Code, rec.Body)
	}
	st = host.CredentialStatus(viewer)
	if st["hasGitHub"] != false || st["githubLogin"] != nil {
		t.Fatalf("CredentialStatus after disconnect = %v", st)
	}
}

// S1: gateway client falls back to static PAT ONLY on ErrNoInstallation, never on arbitrary mint errors.
func TestGatewayClientNeverFallsBackToPATOnMintError(t *testing.T) {
	ctx := context.Background()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	pemKey := pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)})
	listed := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/app/installations":
			if listed++; listed == 1 {
				http.Error(w, "upstream outage", http.StatusInternalServerError)
				return
			}
			_ = json.NewEncoder(w).Encode([]map[string]any{{"id": 1, "account": map[string]any{"login": "broken-org"}}})
		case "/repos/uninstalled/r/pulls/1":
			if r.Header.Get("Authorization") != "Bearer pat-fallback" {
				http.Error(w, "wrong token", http.StatusUnauthorized)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"state": "open", "title": "ok", "html_url": "u"})
		case "/repos/broken-org/r/pulls/1":
			t.Error("called repo API with PAT after a 500 mint error")
			http.Error(w, "should not happen", http.StatusInternalServerError)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)

	installs, err := ghinstall.NewWithVault(ghinstall.Config{
		AppID: "5", PrivateKey: pemKey, Org: "broken-org", BaseURL: srv.URL,
	}, &moduletest.Vault{}, nil, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	gw := buildGatewayClient(installs, "pat-fallback", "broken-org", "github.com", srv.URL)

	if _, err := gw.GetPullRequest(ctx, "broken-org/r", 1); err == nil {
		t.Fatal("GetPullRequest succeeded after a 500 installation list; PAT must not mask mint errors")
	}
	pr, err := gw.GetPullRequest(ctx, "uninstalled/r", 1)
	if err != nil || pr.Title != "ok" {
		t.Fatalf("GetPullRequest on uninstalled owner = %+v, %v; want PAT fallback", pr, err)
	}
}

func TestProvisionRegistersWorkloadTokensAndRevokesOnStop(t *testing.T) {
	ctx := context.Background()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	pemKey := pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)})
	var revoked []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/app/installations":
			_ = json.NewEncoder(w).Encode([]map[string]any{{"id": 1, "account": map[string]any{"login": "example-org"}}})
		case r.Method == http.MethodPost && r.URL.Path == "/app/installations/1/access_tokens":
			_ = json.NewEncoder(w).Encode(map[string]any{"token": "ghs_tok_1", "expires_at": time.Now().Add(time.Hour).UTC().Format(time.RFC3339)})
		case r.Method == http.MethodGet && r.URL.Path == "/app":
			_ = json.NewEncoder(w).Encode(map[string]any{"id": 5, "slug": "poseidon"})
		case r.Method == http.MethodGet && r.URL.Path == "/users/poseidon[bot]":
			_ = json.NewEncoder(w).Encode(map[string]any{"id": 99, "login": "poseidon[bot]"})
		case r.Method == http.MethodDelete && r.URL.Path == "/installation/token":
			revoked = append(revoked, r.Header.Get("Authorization"))
			w.WriteHeader(http.StatusNoContent)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)

	host := moduletest.New(t, New(),
		moduletest.WithVCSProvider(&moduletest.VCSProvider{Org: "example-org"}),
		moduletest.WithEnv("POSEIDON_GITHUB_APP_ID", "5"),
		moduletest.WithEnv("POSEIDON_GITHUB_APP_PRIVATE_KEY", string(pemKey)),
		moduletest.WithEnv("POSEIDON_GITHUB_APP_REPO_SCOPE", "installation"),
		moduletest.WithEnv("POSEIDON_GITHUB_API_BASE_URL", srv.URL),
	)
	srcs := host.WorkloadTokens()
	if len(srcs) != 1 {
		t.Fatalf("WorkloadTokens len = %d, want 1", len(srcs))
	}
	if info := srcs[0].Info(); info.ID != "github" || info.Host != "github.com" || info.NotConnectedCode != "github_not_connected" {
		t.Fatalf("WorkloadTokens[0].Info() = %+v", info)
	}
	env, err := srcs[0].WorkloadEnv(ctx, "ves-1", "alice@example.com", false)
	if err != nil || env.Provider != "github" || env.Primary != "ghs_tok_1" || env.Env["GITHUB_TOKEN"] != "ghs_tok_1" || env.Env["GH_HOST"] != "github.com" {
		t.Fatalf("WorkloadEnv = %+v, %v", env, err)
	}
	host.StopVessel(ctx, "ves-1")
	if len(revoked) != 1 || revoked[0] != "token ghs_tok_1" {
		t.Fatalf("revoked on StopVessel = %v, want [token ghs_tok_1]", revoked)
	}
}

func TestProvisionWorkloadSecretPublishRevokeAndDisconnect(t *testing.T) {
	ctx := context.Background()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	pemKey := pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)})
	var revoked []string
	tokSeq := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/app/installations":
			_ = json.NewEncoder(w).Encode([]map[string]any{{"id": 1, "account": map[string]any{"login": "example-org"}}})
		case r.Method == http.MethodPost && r.URL.Path == "/app/installations/1/access_tokens":
			tokSeq++
			_ = json.NewEncoder(w).Encode(map[string]any{
				"token":      "ghs_pub_" + string(rune('0'+tokSeq)),
				"expires_at": time.Now().Add(time.Hour).UTC().Format(time.RFC3339),
			})
		case r.Method == http.MethodDelete && r.URL.Path == "/installation/token":
			revoked = append(revoked, r.Header.Get("Authorization"))
			w.WriteHeader(http.StatusNoContent)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)

	vp := &moduletest.VCSProvider{Org: "example-org"}
	host := moduletest.New(t, New(),
		moduletest.WithVCSProvider(vp),
		moduletest.WithEnv("POSEIDON_GITHUB_APP_ID", "5"),
		moduletest.WithEnv("POSEIDON_GITHUB_APP_PRIVATE_KEY", string(pemKey)),
		moduletest.WithEnv("POSEIDON_GITHUB_APP_REPO_SCOPE", "installation"),
		moduletest.WithEnv("POSEIDON_GITHUB_API_BASE_URL", srv.URL),
	)
	prov := host.Offered()[vcsapi.ServiceName].(vcsapi.Provider)

	owner := &metav1.OwnerReference{APIVersion: "workloads.example.org/v1", Kind: "Workspace", Name: "dev-1", UID: "uid-1"}
	renewAt, err := prov.Tokens().Publish(ctx, "workspace/dev-1", "alice@example.com", vcsapi.TokenOptions{ReadOnly: true},
		vcsapi.TokenSecret{Name: "dev-1-vcs", Owner: owner})
	if err != nil || renewAt.IsZero() {
		t.Fatalf("Publish = %v, %v", renewAt, err)
	}
	secs := vp.WorkloadSecrets()
	rec, ok := secs["dev-1-vcs"]
	if !ok {
		t.Fatalf("WorkloadSecrets = %v, want dev-1-vcs", secs)
	}
	if string(rec.Data["token"]) != "ghs_pub_1" ||
		string(rec.Data["tokens"]) != "example-org=ghs_pub_1" ||
		len(rec.Data["expires"]) == 0 ||
		string(rec.Data["host"]) != "github.com" ||
		string(rec.Data["username"]) != "x-access-token" {
		t.Fatalf("published secret data = %v", rec.Data)
	}
	if err := prov.Tokens().Revoke(ctx, "workspace/dev-1"); err != nil {
		t.Fatalf("Revoke: %v", err)
	}
	if len(vp.WorkloadSecrets()) != 0 || !slices.Contains(vp.DeletedWorkloadSecrets(), "dev-1-vcs") {
		t.Fatalf("after Revoke: secrets=%v deleted=%v", vp.WorkloadSecrets(), vp.DeletedWorkloadSecrets())
	}
	if len(revoked) != 1 || revoked[0] != "token ghs_pub_1" {
		t.Fatalf("revoked = %v, want [token ghs_pub_1]", revoked)
	}

	// Disconnect evicts and revokes active workload tokens owned by that person.
	if _, err := prov.Tokens().Publish(ctx, "workspace/dev-2", "alice@example.com", vcsapi.TokenOptions{ReadOnly: true},
		vcsapi.TokenSecret{Name: "dev-2-vcs", Owner: owner}); err != nil {
		t.Fatalf("Publish dev-2: %v", err)
	}
	viewer := moduleapi.Viewer{UserID: "alice@example.com", Email: "alice@example.com", Surface: moduleapi.SurfaceDashboard}
	if rec := host.Do(&viewer, http.MethodDelete, "/api/user/credentials/github", ""); rec.Code != http.StatusNoContent {
		t.Fatalf("DELETE /api/user/credentials/github = %d", rec.Code)
	}
	if len(vp.WorkloadSecrets()) != 0 || !slices.Contains(vp.DeletedWorkloadSecrets(), "dev-2-vcs") {
		t.Fatalf("after Disconnect: secrets=%v deleted=%v", vp.WorkloadSecrets(), vp.DeletedWorkloadSecrets())
	}
	if len(revoked) != 2 || revoked[1] != "token ghs_pub_2" {
		t.Fatalf("revoked after Disconnect = %v, want 2 tokens", revoked)
	}
}

func TestOpenPROpenerTranslatesAuthErrors(t *testing.T) {
	for status, want := range map[int]error{
		http.StatusUnauthorized: moduleapi.ErrVCSUnauthorized,
		http.StatusForbidden:    moduleapi.ErrVCSForbidden,
		http.StatusBadGateway:   moduleapi.ErrVCSUnavailable,
	} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("X-GitHub-Request-Id", "C0DE:42")
			http.Error(w, `{"message":"refused"}`, status)
		}))
		t.Cleanup(srv.Close)
		p := &provider{host: "github.com", apiBaseURL: srv.URL, httpClient: srv.Client()}
		_, err := p.OpenPullRequest(context.Background(), moduleapi.PRCredential{Token: "ghu_1", Login: "alice"}, "o/r",
			moduleapi.NewPullRequest{Title: "t", Head: "h", Base: "main"})
		if !errors.Is(err, want) || !strings.Contains(err.Error(), "(request id C0DE:42)") {
			t.Errorf("status %d -> err = %v, want %v naming the request id", status, err, want)
		}
	}
}

func TestRenovateTriageAsksAboutAGoneVessel(t *testing.T) {
	cluster := &moduletest.Cluster{Vessels: map[string]moduleapi.VesselInfo{
		"idle":     {Phase: "Running"},
		"booting":  {},
		"sleeping": {Phase: "Sleeping"},
		"failed":   {Phase: "Failed"},
	}}
	h := moduletest.NewHost(t, New().Manifest(), moduletest.WithCluster(cluster),
		moduletest.WithEnv("POSEIDON_RENOVATE_TRIAGE_ENABLED", "true"))
	triage := newRenovateTriage(h, ghclient.New("token", "", nil), &renovate.Store{}, nil)
	if triage == nil {
		t.Fatal("triage off when enabled with a token and a ledger")
	}
	for name, want := range map[string]bool{
		"gone": false, "idle": true, "booting": true, "sleeping": true, "failed": false,
	} {
		if got := triage.SessionReachable(context.Background(), name); got != want {
			t.Errorf("SessionReachable(%s) = %v, want %v", name, got, want)
		}
	}
}

func TestRenovateTriageNeedsATokenAndItsSwitch(t *testing.T) {
	gh := ghclient.New("token", "", nil)
	on := moduletest.WithEnv("POSEIDON_RENOVATE_TRIAGE_ENABLED", "true")
	if newRenovateTriage(moduletest.NewHost(t, New().Manifest(), on), nil, &renovate.Store{}, nil) != nil {
		t.Error("no token: triage wired")
	}
	if newRenovateTriage(moduletest.NewHost(t, New().Manifest()), gh, &renovate.Store{}, nil) != nil {
		t.Error("not enabled: triage wired")
	}
	h := moduletest.NewHost(t, New().Manifest(), on)
	triage := newRenovateTriage(h, gh, &renovate.Store{}, nil)
	if triage == nil {
		t.Fatal("enabled: triage not wired")
	}
	if !slices.Equal(triage.BotLogins, []string{"renovate[bot]"}) {
		t.Errorf("no login set: BotLogins = %q", triage.BotLogins)
	}
}

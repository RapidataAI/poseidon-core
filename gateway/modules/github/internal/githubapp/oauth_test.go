package githubapp

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"
)

func testClient(t *testing.T, handler http.HandlerFunc) (*Client, *httptest.Server) {
	t.Helper()
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)
	return NewClient(Config{
		ClientID:     "Iv23li-test",
		ClientSecret: testSecret,
		RedirectURL:  "https://poseidon.example/auth/github/callback",
		TokenURL:     srv.URL + "/login/oauth/access_token",
		APIBaseURL:   srv.URL,
	}, srv.Client()), srv
}

func TestExchangeReturnsTokenPair(t *testing.T) {
	var form url.Values
	client, _ := testClient(t, func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		form = r.PostForm
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"access_token":"ghu_a","refresh_token":"ghr_a",
			"expires_in":28800,"refresh_token_expires_in":15897600,"token_type":"bearer"}`))
	})

	tok, err := client.Exchange(context.Background(), "the-code")
	if err != nil {
		t.Fatalf("Exchange: %v", err)
	}
	if tok.AccessToken != "ghu_a" || tok.RefreshToken != "ghr_a" {
		t.Errorf("tokens = %q/%q; want ghu_a/ghr_a", tok.AccessToken, tok.RefreshToken)
	}
	if d := time.Until(tok.ExpiresAt); d < 7*time.Hour || d > 9*time.Hour {
		t.Errorf("expires in %v; want ~8h", d)
	}
	if tok.RefreshTokenExpiresAt.IsZero() {
		t.Error("refresh expiry not recorded")
	}
	if form.Get("code") != "the-code" || form.Get("client_secret") != testSecret {
		t.Errorf("posted form = %v; want the code and the client secret", form)
	}
	if form.Get("redirect_uri") != "https://poseidon.example/auth/github/callback" {
		t.Errorf("redirect_uri = %q; GitHub matches it byte-for-byte", form.Get("redirect_uri"))
	}
}

// GitHub answers a dead code or a consumed refresh token with HTTP 200 and an
// `error` field, so the status line alone can never be read as success.
func TestExchangeRejectsErrorInTwoHundred(t *testing.T) {
	client, _ := testClient(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"error":"bad_verification_code","error_description":"expired"}`))
	})

	_, err := client.Exchange(context.Background(), "stale")
	if !errors.Is(err, ErrRejected) {
		t.Fatalf("err = %v; want ErrRejected", err)
	}
}

func TestRefreshSendsGrantType(t *testing.T) {
	var form url.Values
	client, _ := testClient(t, func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		form = r.PostForm
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"access_token":"ghu_b","refresh_token":"ghr_b","expires_in":28800}`))
	})

	tok, err := client.Refresh(context.Background(), "ghr_a")
	if err != nil {
		t.Fatalf("Refresh: %v", err)
	}
	if tok.RefreshToken != "ghr_b" {
		t.Errorf("refresh token = %q; want the rotated ghr_b", tok.RefreshToken)
	}
	if form.Get("grant_type") != "refresh_token" || form.Get("refresh_token") != "ghr_a" {
		t.Errorf("posted form = %v; want a refresh_token grant", form)
	}
}

func TestRefreshWithoutTokenIsRejectedWithoutACall(t *testing.T) {
	called := false
	client, _ := testClient(t, func(http.ResponseWriter, *http.Request) { called = true })

	if _, err := client.Refresh(context.Background(), "  "); !errors.Is(err, ErrRejected) {
		t.Fatalf("err = %v; want ErrRejected", err)
	}
	if called {
		t.Error("called GitHub with an empty refresh token")
	}
}

func TestConfigFromEnv(t *testing.T) {
	t.Run("off when no client id", func(t *testing.T) {
		cfg, err := ConfigFromEnv()
		if err != nil || cfg != nil {
			t.Fatalf("ConfigFromEnv = %v, %v; want nil, nil", cfg, err)
		}
	})
	t.Run("client id alone is a misconfiguration", func(t *testing.T) {
		t.Setenv("POSEIDON_GITHUB_APP_CLIENT_ID", "Iv23li-test")
		if _, err := ConfigFromEnv(); err == nil {
			t.Fatal("ConfigFromEnv accepted a client id with no secret")
		}
	})
	t.Run("complete", func(t *testing.T) {
		t.Setenv("POSEIDON_GITHUB_APP_CLIENT_ID", "Iv23li-test")
		t.Setenv("POSEIDON_GITHUB_APP_CLIENT_SECRET", testSecret)
		t.Setenv("POSEIDON_GITHUB_APP_REDIRECT_URL", "https://poseidon.example/auth/github/callback")
		t.Setenv("POSEIDON_GITHUB_APP_SLUG", "poseidon-bot")
		cfg, err := ConfigFromEnv()
		if err != nil {
			t.Fatalf("ConfigFromEnv: %v", err)
		}
		if cfg.InstallURL() != "https://github.com/apps/poseidon-bot/installations/new" {
			t.Errorf("InstallURL = %q", cfg.InstallURL())
		}
	})
}

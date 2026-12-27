package auth

import (
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestParseDuration(t *testing.T) {
	for in, want := range map[string]time.Duration{
		"7d": 7 * 24 * time.Hour, "2w": 14 * 24 * time.Hour, "90m": 90 * time.Minute, "1h30m": 90 * time.Minute,
	} {
		if got, err := ParseDuration(in); err != nil || got != want {
			t.Errorf("ParseDuration(%q) = %v, %v; want %v", in, got, err, want)
		}
	}
	for _, in := range []string{"7 days", "d", "1.5d", ""} {
		if _, err := ParseDuration(in); err == nil {
			t.Errorf("ParseDuration(%q) accepted", in)
		}
	}
}

func TestSessionConfigFromEnv(t *testing.T) {
	t.Run("defaults", func(t *testing.T) {
		got, err := sessionConfigFromEnv()
		if err != nil || got != DefaultSessionConfig {
			t.Fatalf("got %+v, %v; want the defaults", got, err)
		}
	})
	t.Run("overrides", func(t *testing.T) {
		t.Setenv("OIDC_SESSION_COOKIE_NAME", "custom_session")
		t.Setenv("OIDC_SESSION_COOKIE_SAMESITE", "Strict")
		t.Setenv("OIDC_SESSION_MAX_LIFETIME", "30d")
		t.Setenv("OIDC_SESSION_MAX_INACTIVE_LIFETIME", "7d")
		t.Setenv("OIDC_SESSION_ROTATION_INTERVAL", "15m")
		t.Setenv("OIDC_SESSION_REVALIDATE_INTERVAL", "2m")
		t.Setenv("OIDC_SESSION_REVALIDATE_GRACE", "30m")
		got, err := sessionConfigFromEnv()
		if err != nil {
			t.Fatal(err)
		}
		want := SessionConfig{
			CookieName: "custom_session", SameSite: http.SameSiteStrictMode,
			MaxLifetime: 30 * 24 * time.Hour, MaxInactiveLifetime: 7 * 24 * time.Hour,
			RotationInterval: 15 * time.Minute, RevalidateInterval: 2 * time.Minute, RevalidateGrace: 30 * time.Minute,
		}
		if got != want {
			t.Fatalf("got %+v, want %+v", got, want)
		}
	})
	for name, env := range map[string][2]string{
		"samesite none":          {"OIDC_SESSION_COOKIE_SAMESITE", "none"},
		"unparsable lifetime":    {"OIDC_SESSION_MAX_LIFETIME", "a week"},
		"zero interval":          {"OIDC_SESSION_REVALIDATE_INTERVAL", "0s"},
		"rotation past inactive": {"OIDC_SESSION_ROTATION_INTERVAL", "4d"},
		"revalidate past grace":  {"OIDC_SESSION_REVALIDATE_INTERVAL", "2h"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Setenv(env[0], env[1])
			if _, err := sessionConfigFromEnv(); err == nil || !strings.Contains(err.Error(), "OIDC_SESSION_") {
				t.Fatalf("want a startup error naming the variable, got %v", err)
			}
		})
	}
}

func TestRequestedScopes(t *testing.T) {
	t.Setenv("OIDC_SCOPES", "profile, email groups offline_access")
	c := Config{Scopes: scopesFromEnv(), UseRefreshToken: true}
	if got, want := c.requestedScopes(), []string{"openid", "profile", "email", "groups", "offline_access"}; !slices.Equal(got, want) {
		t.Fatalf("with refresh tokens: %v, want %v", got, want)
	}
	c.UseRefreshToken = false
	if got := c.requestedScopes(); slices.Contains(got, "offline_access") {
		t.Fatalf("without refresh tokens offline_access is still requested: %v", got)
	}
}

func TestClientAuthFromEnv(t *testing.T) {
	tests := []struct {
		name, method, secret, file string
		want                       ClientAuth
		wantErr                    bool
	}{
		{name: "public by default", want: ClientAuthNone},
		{name: "a secret implies secret", secret: "s3cret", want: ClientAuthSecret},
		{name: "assertion", method: "assertion", file: "/var/run/secrets/oidc/token", want: ClientAuthAssertion},
		{name: "assertion without file", method: "assertion", wantErr: true},
		{name: "secret without secret", method: "secret", wantErr: true},
		{name: "unknown method", method: "private_key_jwt", wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv("OIDC_CLIENT_AUTH", tt.method)
			t.Setenv("OIDC_CLIENT_SECRET", tt.secret)
			t.Setenv("OIDC_CLIENT_ASSERTION_FILE", tt.file)
			got, _, _, err := clientAuthFromEnv()
			if (err != nil) != tt.wantErr || (!tt.wantErr && got != tt.want) {
				t.Fatalf("got %q, %v; want %q, error %v", got, err, tt.want, tt.wantErr)
			}
		})
	}
}

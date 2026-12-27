// Package auth signs people in to the gateway with OIDC (authorization code + PKCE) against any
// identity provider, and keeps their sessions.
package auth

import (
	"encoding/hex"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/RapidataAI/poseidon-core/pkg/hostutil"
)

// Config holds the OIDC configuration loaded from environment variables.
type Config struct {
	// IssuerURL is the OIDC issuer (e.g., "https://auth.example.com").
	// Discovery endpoint is at {IssuerURL}/.well-known/openid-configuration.
	IssuerURL string

	// ClientID is the OAuth client ID registered in the identity service.
	ClientID string

	// ClientAuth is how the gateway authenticates to the token endpoint. PKCE is used with every method.
	ClientAuth ClientAuth
	// ClientSecret is the client_secret for ClientAuthSecret.
	ClientSecret string
	// ClientAssertionFile holds the JWT sent as client_assertion for ClientAuthAssertion; read on every call.
	ClientAssertionFile string

	// Scopes are requested at login; offline_access is added or removed to match UseRefreshToken.
	Scopes []string

	// GroupsClaim is the dotted path of the ID token or userinfo claim listing the person's
	// groups (POSEIDON_OIDC_GROUPS_CLAIM); empty reads none.
	GroupsClaim string

	// UseRefreshToken re-checks each session with the IdP; without it a session lasts Session.RevalidateGrace.
	UseRefreshToken bool

	// TrustUnverifiedEmail signs in a login whose IdP never says its email is verified, never onto an
	// existing person; only for an IdP whose emails users cannot set (OIDC_TRUST_UNVERIFIED_EMAIL).
	TrustUnverifiedEmail bool

	// RedirectURL is the callback URL on the gateway (e.g., "https://poseidon.example.com/auth/callback").
	RedirectURL string

	// DashboardURL is the origin people sign in on and the only host the session cookie reaches
	// (e.g., "https://poseidon.example.com"); empty treats every host as the dashboard.
	DashboardURL string
	// SessionBaseDomain is the vessels' host base (SESSION_BASE_DOMAIN); empty means no vessel hosts.
	SessionBaseDomain string
	// SessionScheme is the scheme vessel hosts are served on (hostutil.SessionScheme); empty is https.
	SessionScheme string

	// CookieSecret is a 32-byte key for AES-256-GCM cookie encryption.
	CookieSecret []byte

	// InsecureCookie omits the Secure attribute on session cookies (local HTTP evaluation only).
	InsecureCookie bool

	// PostLogoutRedirectURL is where the identity provider redirects after logout.
	// Derived from RedirectURL by stripping the path (e.g., "https://poseidon.example.com/").
	PostLogoutRedirectURL string

	Session SessionConfig
}

// SessionConfig is how long a dashboard session lives and how often it is re-checked.
type SessionConfig struct {
	CookieName string
	SameSite   http.SameSite
	// MaxLifetime ends a session this long after login, however active.
	MaxLifetime time.Duration
	// MaxInactiveLifetime ends a session not rotated (no dashboard request) for this long.
	MaxInactiveLifetime time.Duration
	// RotationInterval replaces the cookie's token on the first dashboard request after it elapses.
	RotationInterval time.Duration
	// RevalidateInterval is the longest a session outlives the IdP withdrawing access.
	RevalidateInterval time.Duration
	// RevalidateGrace refuses a session whose last successful re-check is older, as while the IdP is down.
	RevalidateGrace time.Duration
}

// ClientAuth is a token-endpoint authentication method.
type ClientAuth string

const (
	// ClientAuthNone is a public client: client_id only.
	ClientAuthNone ClientAuth = "none"
	// ClientAuthSecret sends client_secret.
	ClientAuthSecret ClientAuth = "secret"
	// ClientAuthAssertion sends a JWT as a jwt-bearer client_assertion (RFC 7523), such as a projected
	// Kubernetes service-account token the IdP trusts as a federated credential.
	ClientAuthAssertion ClientAuth = "assertion"
)

func clientAuthFromEnv() (ClientAuth, string, string, error) {
	secret := os.Getenv("OIDC_CLIENT_SECRET")
	file := strings.TrimSpace(os.Getenv("OIDC_CLIENT_ASSERTION_FILE"))
	method := ClientAuth(strings.ToLower(strings.TrimSpace(os.Getenv("OIDC_CLIENT_AUTH"))))
	if method == "" {
		method = ClientAuthNone
		if secret != "" {
			method = ClientAuthSecret
		}
	}
	switch method {
	case ClientAuthNone:
	case ClientAuthSecret:
		if secret == "" {
			return "", "", "", fmt.Errorf("OIDC_CLIENT_AUTH=secret needs OIDC_CLIENT_SECRET")
		}
	case ClientAuthAssertion:
		if file == "" {
			return "", "", "", fmt.Errorf("OIDC_CLIENT_AUTH=assertion needs OIDC_CLIENT_ASSERTION_FILE")
		}
	default:
		return "", "", "", fmt.Errorf("OIDC_CLIENT_AUTH must be none, secret or assertion, got %q", method)
	}
	return method, secret, file, nil
}

// DefaultSessionConfig is what an unset variable falls back to.
var DefaultSessionConfig = SessionConfig{
	CookieName:          "poseidon_session",
	SameSite:            http.SameSiteLaxMode,
	MaxLifetime:         7 * 24 * time.Hour,
	MaxInactiveLifetime: 3 * 24 * time.Hour,
	RotationInterval:    10 * time.Minute,
	RevalidateInterval:  5 * time.Minute,
	RevalidateGrace:     time.Hour,
}

// DefaultScopes are requested when OIDC_SCOPES is unset.
var DefaultScopes = []string{"openid", "profile", "email"}

func sessionConfigFromEnv() (SessionConfig, error) {
	c := DefaultSessionConfig
	if v := strings.TrimSpace(os.Getenv("OIDC_SESSION_COOKIE_NAME")); v != "" {
		c.CookieName = v
	}
	switch v := strings.ToLower(strings.TrimSpace(os.Getenv("OIDC_SESSION_COOKIE_SAMESITE"))); v {
	case "", "lax":
	case "strict":
		c.SameSite = http.SameSiteStrictMode
	default:
		return c, fmt.Errorf("OIDC_SESSION_COOKIE_SAMESITE must be lax or strict, got %q", v)
	}
	for _, d := range []struct {
		env, val string
		dst      *time.Duration
	}{
		{"OIDC_SESSION_MAX_LIFETIME", os.Getenv("OIDC_SESSION_MAX_LIFETIME"), &c.MaxLifetime},
		{"OIDC_SESSION_MAX_INACTIVE_LIFETIME", os.Getenv("OIDC_SESSION_MAX_INACTIVE_LIFETIME"), &c.MaxInactiveLifetime},
		{"OIDC_SESSION_ROTATION_INTERVAL", os.Getenv("OIDC_SESSION_ROTATION_INTERVAL"), &c.RotationInterval},
		{"OIDC_SESSION_REVALIDATE_INTERVAL", os.Getenv("OIDC_SESSION_REVALIDATE_INTERVAL"), &c.RevalidateInterval},
		{"OIDC_SESSION_REVALIDATE_GRACE", os.Getenv("OIDC_SESSION_REVALIDATE_GRACE"), &c.RevalidateGrace},
	} {
		v := strings.TrimSpace(d.val)
		if v == "" {
			continue
		}
		parsed, err := ParseDuration(v)
		if err != nil || parsed <= 0 {
			return c, fmt.Errorf("%s must be a positive duration such as 30m, 12h or 7d, got %q", d.env, v)
		}
		*d.dst = parsed
	}
	if c.RotationInterval >= c.MaxInactiveLifetime {
		return c, fmt.Errorf("OIDC_SESSION_ROTATION_INTERVAL (%s) must be shorter than OIDC_SESSION_MAX_INACTIVE_LIFETIME (%s)", c.RotationInterval, c.MaxInactiveLifetime)
	}
	if c.RevalidateInterval >= c.RevalidateGrace {
		return c, fmt.Errorf("OIDC_SESSION_REVALIDATE_INTERVAL (%s) must be shorter than OIDC_SESSION_REVALIDATE_GRACE (%s)", c.RevalidateInterval, c.RevalidateGrace)
	}
	return c, nil
}

// ParseDuration reads a Go duration, or a whole number of days ("7d") or weeks ("2w").
func ParseDuration(v string) (time.Duration, error) {
	for suffix, unit := range map[string]time.Duration{"d": 24 * time.Hour, "w": 7 * 24 * time.Hour} {
		if n, ok := strings.CutSuffix(v, suffix); ok {
			i, err := strconv.Atoi(n)
			if err != nil {
				return 0, err
			}
			return time.Duration(i) * unit, nil
		}
	}
	return time.ParseDuration(v)
}

func scopesFromEnv() []string {
	scopes := strings.Fields(strings.ReplaceAll(os.Getenv("OIDC_SCOPES"), ",", " "))
	if len(scopes) == 0 {
		scopes = slices.Clone(DefaultScopes)
	}
	if !slices.Contains(scopes, "openid") {
		scopes = append([]string{"openid"}, scopes...)
	}
	return scopes
}

// requestedScopes are Scopes with offline_access present exactly when refresh tokens are used.
func (c Config) requestedScopes() []string {
	out := slices.DeleteFunc(slices.Clone(c.Scopes), func(s string) bool { return s == "offline_access" })
	if c.UseRefreshToken {
		out = append(out, "offline_access")
	}
	return out
}

// ConfigFromEnv loads OIDC configuration from environment variables.
// Returns nil if OIDC_ISSUER_URL is not set (auth disabled).
func ConfigFromEnv() (*Config, error) {
	issuer := os.Getenv("OIDC_ISSUER_URL")
	if issuer == "" {
		return nil, nil // Auth disabled
	}

	clientID := os.Getenv("OIDC_CLIENT_ID")
	if clientID == "" {
		return nil, fmt.Errorf("OIDC_CLIENT_ID is required when OIDC_ISSUER_URL is set")
	}

	redirectURL := os.Getenv("OIDC_REDIRECT_URL")
	if redirectURL == "" {
		return nil, fmt.Errorf("OIDC_REDIRECT_URL is required when OIDC_ISSUER_URL is set")
	}

	secretHex := os.Getenv("OIDC_COOKIE_SECRET")
	if secretHex == "" {
		return nil, fmt.Errorf("OIDC_COOKIE_SECRET is required when OIDC_ISSUER_URL is set")
	}

	secret, err := hex.DecodeString(secretHex)
	if err != nil {
		return nil, fmt.Errorf("OIDC_COOKIE_SECRET must be hex-encoded: %w", err)
	}
	if len(secret) != 32 {
		return nil, fmt.Errorf("OIDC_COOKIE_SECRET must be 32 bytes (64 hex chars), got %d bytes", len(secret))
	}

	dashboardURL := originOf(redirectURL)
	if dashboardURL == "" {
		return nil, fmt.Errorf("OIDC_REDIRECT_URL %q is not an absolute URL", redirectURL)
	}
	// Derive post-logout redirect from the redirect URL's origin, or allow override.
	postLogoutRedirectURL := os.Getenv("OIDC_POST_LOGOUT_REDIRECT_URL")
	if postLogoutRedirectURL == "" {
		postLogoutRedirectURL = dashboardURL + "/"
	}

	session, err := sessionConfigFromEnv()
	if err != nil {
		return nil, err
	}
	useRefresh := true
	if v := strings.TrimSpace(os.Getenv("OIDC_USE_REFRESH_TOKEN")); v != "" {
		if useRefresh, err = strconv.ParseBool(v); err != nil {
			return nil, fmt.Errorf("OIDC_USE_REFRESH_TOKEN must be true or false, got %q", v)
		}
	}
	trustUnverified := false
	if v := strings.TrimSpace(os.Getenv("OIDC_TRUST_UNVERIFIED_EMAIL")); v != "" {
		if trustUnverified, err = strconv.ParseBool(v); err != nil {
			return nil, fmt.Errorf("OIDC_TRUST_UNVERIFIED_EMAIL must be true or false, got %q", v)
		}
	}

	clientAuth, clientSecret, assertionFile, err := clientAuthFromEnv()
	if err != nil {
		return nil, err
	}
	sessionScheme, err := hostutil.SessionScheme(os.Getenv("SESSION_SCHEME"), os.Getenv("SESSION_BASE_DOMAIN"))
	if err != nil {
		return nil, err
	}

	return &Config{
		TrustUnverifiedEmail:  trustUnverified,
		IssuerURL:             issuer,
		ClientID:              clientID,
		ClientAuth:            clientAuth,
		ClientSecret:          clientSecret,
		ClientAssertionFile:   assertionFile,
		Scopes:                scopesFromEnv(),
		GroupsClaim:           strings.TrimSpace(os.Getenv("POSEIDON_OIDC_GROUPS_CLAIM")),
		UseRefreshToken:       useRefresh,
		Session:               session,
		RedirectURL:           redirectURL,
		DashboardURL:          dashboardURL,
		SessionBaseDomain:     os.Getenv("SESSION_BASE_DOMAIN"),
		SessionScheme:         sessionScheme,
		CookieSecret:          secret,
		PostLogoutRedirectURL: postLogoutRedirectURL,
	}, nil
}

// originOf is raw's scheme and host, or "" when raw is no absolute URL.
func originOf(raw string) string {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Scheme == "" || u.Host == "" {
		return ""
	}
	return u.Scheme + "://" + u.Host
}

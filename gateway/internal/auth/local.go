package auth

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"fmt"
	"html"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/RapidataAI/poseidon-core/pkg/hostutil"
)

// LocalIssuer is the issuer local login's single account signs in under.
const LocalIssuer = "local"

const (
	defaultLocalEmail = "admin@poseidon.local"
	defaultLocalName  = "Admin"

	localLoginMaxFailures   = 10
	localLoginWindow        = 5 * time.Minute
	localLoginMaxTrackedIPs = 10_000
)

// LocalConfig holds settings for built-in single-admin local login (quickstart / evaluation).
type LocalConfig struct {
	Email             string
	Name              string
	Password          string // empty: LoadOrCreateLocalPassword fills it
	CookieSecret      []byte // empty: generated at startup
	DashboardURL      string
	SessionBaseDomain string
	SessionScheme     string
	InsecureCookie    bool
	Session           SessionConfig
}

type localAuth struct {
	email    string
	name     string
	password string
	limiter  loginRateLimiter
}

type loginWindow struct {
	count   int
	resetAt time.Time
}

type loginRateLimiter struct {
	mu       sync.Mutex
	attempts map[string]loginWindow
}

func (l *loginRateLimiter) allow(ip string, now time.Time) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	w, ok := l.attempts[ip]
	if !ok || now.After(w.resetAt) {
		return true
	}
	return w.count < localLoginMaxFailures
}

func (l *loginRateLimiter) recordFailure(ip string, now time.Time) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.attempts == nil {
		l.attempts = make(map[string]loginWindow)
	}
	if len(l.attempts) >= localLoginMaxTrackedIPs {
		for k, w := range l.attempts {
			if now.After(w.resetAt) {
				delete(l.attempts, k)
			}
		}
		if len(l.attempts) >= localLoginMaxTrackedIPs {
			l.attempts = make(map[string]loginWindow)
		}
	}
	w, ok := l.attempts[ip]
	if !ok || now.After(w.resetAt) {
		l.attempts[ip] = loginWindow{count: 1, resetAt: now.Add(localLoginWindow)}
		return
	}
	w.count++
	l.attempts[ip] = w
}

func (l *loginRateLimiter) reset(ip string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	delete(l.attempts, ip)
}

func clientIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(strings.TrimSpace(r.RemoteAddr))
	if err != nil {
		host = strings.TrimSpace(r.RemoteAddr)
	}
	if addr, err := netip.ParseAddr(host); err == nil && (addr.IsPrivate() || addr.IsLoopback()) {
		for _, hdr := range slices.Backward(r.Header.Values("X-Forwarded-For")) {
			for _, p := range slices.Backward(strings.Split(hdr, ",")) {
				if ip := strings.TrimSpace(p); ip != "" {
					return ip
				}
			}
		}
	}
	return host
}

// LocalConfigFromEnv reads built-in local auth settings. Returns nil when disabled.
func LocalConfigFromEnv() (*LocalConfig, error) {
	raw := strings.TrimSpace(os.Getenv("POSEIDON_LOCAL_AUTH_ENABLED"))
	if raw == "" {
		return nil, nil
	}
	enabled, err := strconv.ParseBool(raw)
	if err != nil {
		return nil, fmt.Errorf("POSEIDON_LOCAL_AUTH_ENABLED must be true or false, got %q", raw)
	}
	if !enabled {
		return nil, nil
	}
	if strings.TrimSpace(os.Getenv("OIDC_ISSUER_URL")) != "" {
		return nil, fmt.Errorf("POSEIDON_LOCAL_AUTH_ENABLED and OIDC_ISSUER_URL are mutually exclusive")
	}

	email := strings.ToLower(strings.TrimSpace(os.Getenv("POSEIDON_LOCAL_AUTH_EMAIL")))
	if email == "" {
		email = defaultLocalEmail
	}
	name := strings.TrimSpace(os.Getenv("POSEIDON_LOCAL_AUTH_NAME"))
	if name == "" {
		name = defaultLocalName
	}

	var cookieSecret []byte
	if secretHex := strings.TrimSpace(os.Getenv("OIDC_COOKIE_SECRET")); secretHex != "" {
		cookieSecret, err = hex.DecodeString(secretHex)
		if err != nil {
			return nil, fmt.Errorf("OIDC_COOKIE_SECRET must be hex-encoded: %w", err)
		}
		if len(cookieSecret) != 32 {
			return nil, fmt.Errorf("OIDC_COOKIE_SECRET must be 32 bytes (64 hex chars), got %d bytes", len(cookieSecret))
		}
	}

	session, err := sessionConfigFromEnv()
	if err != nil {
		return nil, err
	}
	sessionScheme, err := hostutil.SessionScheme(os.Getenv("SESSION_SCHEME"), os.Getenv("SESSION_BASE_DOMAIN"))
	if err != nil {
		return nil, err
	}

	publicURL := strings.ToLower(strings.TrimSpace(os.Getenv("GATEWAY_PUBLIC_URL")))
	return &LocalConfig{
		Email:             email,
		Name:              name,
		Password:          os.Getenv("POSEIDON_LOCAL_AUTH_PASSWORD"),
		CookieSecret:      cookieSecret,
		DashboardURL:      originOf(publicURL),
		SessionBaseDomain: os.Getenv("SESSION_BASE_DOMAIN"),
		SessionScheme:     sessionScheme,
		InsecureCookie:    strings.HasPrefix(publicURL, "http://"),
		Session:           session,
	}, nil
}

// NewLocalHandler builds a Handler backed by built-in local login.
func NewLocalHandler(cfg LocalConfig) (*Handler, error) {
	email := strings.ToLower(strings.TrimSpace(cfg.Email))
	if email == "" {
		email = defaultLocalEmail
	}
	name := strings.TrimSpace(cfg.Name)
	if name == "" {
		name = defaultLocalName
	}
	if cfg.Password == "" {
		return nil, errors.New("local auth needs a password")
	}
	cookieSecret := cfg.CookieSecret
	if len(cookieSecret) == 0 {
		cookieSecret = make([]byte, 32)
		if _, err := rand.Read(cookieSecret); err != nil {
			return nil, fmt.Errorf("generating local auth cookie secret: %w", err)
		}
	}
	return &Handler{
		config: Config{
			DashboardURL:      cfg.DashboardURL,
			SessionBaseDomain: cfg.SessionBaseDomain,
			SessionScheme:     cfg.SessionScheme,
			CookieSecret:      cookieSecret,
			InsecureCookie:    cfg.InsecureCookie,
			Session:           cfg.Session,
		},
		local: &localAuth{
			email:    email,
			name:     name,
			password: cfg.Password,
		},
	}, nil
}

func (h *Handler) handleLocalLogin(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		if mode := r.Header.Get("Sec-Fetch-Mode"); mode != "" && mode != "navigate" {
			WriteUnauthorized(w)
			return
		}
		rd := h.safeRedirect(r.URL.Query().Get("rd"))
		h.renderLocalLoginPage(w, http.StatusOK, "", rd, "")
	case http.MethodPost:
		r.Body = http.MaxBytesReader(w, r.Body, 4<<10)
		if err := r.ParseForm(); err != nil {
			h.renderLocalLoginPage(w, http.StatusBadRequest, "", "/", "Invalid form submission.")
			return
		}
		email := strings.ToLower(strings.TrimSpace(r.FormValue("email")))
		password := r.FormValue("password")
		rd := h.safeRedirect(r.FormValue("rd"))
		ip, now := clientIP(r), h.nowTime()
		if !h.local.limiter.allow(ip, now) {
			h.renderLocalLoginPage(w, http.StatusTooManyRequests, email, rd,
				"Too many failed login attempts. Try again later.")
			return
		}
		emailOK := subtle.ConstantTimeCompare([]byte(email), []byte(h.local.email)) == 1
		passOK := subtle.ConstantTimeCompare([]byte(password), []byte(h.local.password)) == 1
		if !emailOK || !passOK {
			h.local.limiter.recordFailure(ip, now)
			h.renderLocalLoginPage(w, http.StatusUnauthorized, email, rd, "Invalid email or password.")
			return
		}
		h.local.limiter.reset(ip)
		user := &User{
			Sub:   "local:" + h.local.email,
			Email: h.local.email,
			Name:  h.local.name,

			EmailVerified: true,
		}
		if !h.resolveUser(w, r, LocalIssuer, user) {
			return
		}
		if err := h.startSession(r.Context(), w, user, ""); err != nil {
			slog.ErrorContext(r.Context(), "local login: failed to start session", "error", err)
			http.Error(w, "internal error", http.StatusInternalServerError)
			return
		}
		http.Redirect(w, r, h.postLoginRedirect(r.Context(), user.ID, rd), http.StatusFound)
	default:
		w.Header().Set("Allow", "GET, POST")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	}
}

func (h *Handler) renderLocalLoginPage(w http.ResponseWriter, status int, email, rd, errMsg string) {
	var errHTML string
	if errMsg != "" {
		errHTML = fmt.Sprintf(`<p style="color:#dc2626;opacity:1;margin-bottom:1rem">%s</p>`, html.EscapeString(errMsg))
	}
	body := fmt.Sprintf(`
  <h1>Sign in to Poseidon</h1>
  <p>Local evaluation login. Without a configured password, read the generated one from the poseidon-local-auth Secret in the gateway&#39;s namespace.</p>
  %s
  <form method="post" action="/auth/login" style="display:flex;flex-direction:column;gap:.75rem;text-align:left">
    <input type="hidden" name="rd" value="%s">
    <label style="display:flex;flex-direction:column;gap:.25rem;font-size:.875rem">Email
      <input type="email" name="email" value="%s" required autocomplete="username"
        style="padding:.55rem .75rem;border-radius:.5rem;border:1px solid #d4d4d8;font:inherit;background:transparent;color:inherit">
    </label>
    <label style="display:flex;flex-direction:column;gap:.25rem;font-size:.875rem">Password
      <input type="password" name="password" required autofocus autocomplete="current-password"
        style="padding:.55rem .75rem;border-radius:.5rem;border:1px solid #d4d4d8;font:inherit;background:transparent;color:inherit">
    </label>
    <button type="submit" style="margin-top:.25rem">Sign in</button>
  </form>`,
		errHTML, html.EscapeString(rd), html.EscapeString(email))
	writeAuthPage(w, status, "Sign in to Poseidon", body)
}

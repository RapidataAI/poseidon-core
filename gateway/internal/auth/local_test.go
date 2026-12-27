package auth

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

func TestLocalConfigFromEnv(t *testing.T) {
	for _, tc := range []struct {
		name    string
		env     map[string]string
		wantNil bool
		wantErr string
		check   func(*testing.T, *LocalConfig)
	}{
		{
			name:    "disabled when unset",
			wantNil: true,
		},
		{
			name:    "disabled when false",
			env:     map[string]string{"POSEIDON_LOCAL_AUTH_ENABLED": "false"},
			wantNil: true,
		},
		{
			name:    "invalid bool",
			env:     map[string]string{"POSEIDON_LOCAL_AUTH_ENABLED": "maybe"},
			wantErr: "POSEIDON_LOCAL_AUTH_ENABLED",
		},
		{
			name: "mutually exclusive with OIDC",
			env: map[string]string{
				"POSEIDON_LOCAL_AUTH_ENABLED": "true",
				"OIDC_ISSUER_URL":             "https://auth.example.com",
			},
			wantErr: "mutually exclusive",
		},
		{
			name: "defaults with http public URL",
			env: map[string]string{
				"POSEIDON_LOCAL_AUTH_ENABLED": "true",
				"GATEWAY_PUBLIC_URL":          "http://localhost:8080",
			},
			check: func(t *testing.T, cfg *LocalConfig) {
				if cfg.Email != defaultLocalEmail || cfg.Name != defaultLocalName {
					t.Errorf("got email=%q name=%q", cfg.Email, cfg.Name)
				}
				if !cfg.InsecureCookie {
					t.Errorf("expected InsecureCookie=true for http:// GATEWAY_PUBLIC_URL")
				}
			},
		},
		{
			name: "https public URL keeps Secure cookies",
			env: map[string]string{
				"POSEIDON_LOCAL_AUTH_ENABLED": "true",
				"POSEIDON_LOCAL_AUTH_EMAIL":   "Ada@Example.com",
				"POSEIDON_LOCAL_AUTH_NAME":    "Ada",
				"GATEWAY_PUBLIC_URL":          "https://poseidon.example.com",
			},
			check: func(t *testing.T, cfg *LocalConfig) {
				if cfg.Email != "ada@example.com" || cfg.Name != "Ada" {
					t.Errorf("got email=%q name=%q", cfg.Email, cfg.Name)
				}
				if cfg.InsecureCookie {
					t.Errorf("expected InsecureCookie=false for https:// GATEWAY_PUBLIC_URL")
				}
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, k := range []string{
				"POSEIDON_LOCAL_AUTH_ENABLED", "POSEIDON_LOCAL_AUTH_EMAIL",
				"POSEIDON_LOCAL_AUTH_NAME", "POSEIDON_LOCAL_AUTH_PASSWORD",
				"OIDC_ISSUER_URL", "OIDC_COOKIE_SECRET", "GATEWAY_PUBLIC_URL",
			} {
				t.Setenv(k, tc.env[k])
			}
			cfg, err := LocalConfigFromEnv()
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("err = %v, want substring %q", err, tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if tc.wantNil {
				if cfg != nil {
					t.Fatalf("got %+v, want nil", cfg)
				}
				return
			}
			if cfg == nil {
				t.Fatal("got nil config")
			}
			if tc.check != nil {
				tc.check(t, cfg)
			}
		})
	}
}

func TestLocalAuthLoginFlow(t *testing.T) {
	now := time.Date(2026, 5, 1, 12, 0, 0, 0, time.UTC)
	const password = "s3cret"
	h, err := NewLocalHandler(LocalConfig{
		Email:          "admin@poseidon.local",
		Name:           "Admin",
		Password:       password,
		InsecureCookie: true,
		Session:        DefaultSessionConfig,
	})
	if err != nil {
		t.Fatalf("NewLocalHandler: %v", err)
	}
	store := newMemSessions()
	h.SetSessionStore(store)
	h.SetUserResolver(func(_ context.Context, issuer string, u *User) error {
		u.ID = issuer + ":" + u.Email
		return nil
	})
	h.now = func() time.Time { return now }

	// GET /auth/login renders form without pre-filling the configured email.
	rec := httptest.NewRecorder()
	h.HandleLogin(rec, httptest.NewRequest(http.MethodGet, "/auth/login?rd=/chats", nil))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `action="/auth/login"`) {
		t.Fatalf("GET /auth/login = %d, body=%q", rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), `value="admin@poseidon.local"`) {
		t.Fatalf("GET /auth/login must not pre-fill configured email")
	}

	// Non-navigation GET gets 401 JSON.
	apiReq := httptest.NewRequest(http.MethodGet, "/auth/login", nil)
	apiReq.Header.Set("Sec-Fetch-Mode", "cors")
	rec = httptest.NewRecorder()
	h.HandleLogin(rec, apiReq)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("non-navigation GET = %d, want 401", rec.Code)
	}

	// Wrong password returns 401.
	form := url.Values{"email": {"admin@poseidon.local"}, "password": {"wrong"}, "rd": {"/chats"}}
	postReq := httptest.NewRequest(http.MethodPost, "/auth/login", strings.NewReader(form.Encode()))
	postReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec = httptest.NewRecorder()
	h.HandleLogin(rec, postReq)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("wrong password = %d, want 401", rec.Code)
	}

	// Correct password creates session and redirects to rd.
	form.Set("password", password)
	postReq = httptest.NewRequest(http.MethodPost, "/auth/login", strings.NewReader(form.Encode()))
	postReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec = httptest.NewRecorder()
	h.HandleLogin(rec, postReq)
	if rec.Code != http.StatusFound || rec.Header().Get("Location") != "/chats" {
		t.Fatalf("POST /auth/login = %d loc=%q, want 302 /chats", rec.Code, rec.Header().Get("Location"))
	}
	cookies := rec.Result().Cookies()
	if len(cookies) == 0 || cookies[0].Secure {
		t.Fatalf("expected non-Secure session cookie, got %+v", cookies)
	}

	// Session remains valid past RevalidateGrace (no IdP refresh needed).
	now = now.Add(DefaultSessionConfig.RevalidateGrace + time.Hour)
	infoReq := httptest.NewRequest(http.MethodGet, "/api/auth/user", nil)
	infoReq.AddCookie(cookies[0])
	rec = httptest.NewRecorder()
	h.HandleUserInfo(rec, infoReq)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"admin@poseidon.local"`) {
		t.Fatalf("GET /api/auth/user after RevalidateGrace = %d body=%q", rec.Code, rec.Body.String())
	}

	// Logout clears session and redirects to /auth/login.
	outReq := httptest.NewRequest(http.MethodPost, "/auth/logout", nil)
	outReq.AddCookie(cookies[0])
	rec = httptest.NewRecorder()
	h.HandleLogout(rec, outReq)
	if rec.Code != http.StatusFound || rec.Header().Get("Location") != "/auth/login" {
		t.Fatalf("POST /auth/logout = %d loc=%q", rec.Code, rec.Header().Get("Location"))
	}

	// Repeated failed logins from one IP hit 429 until the window elapses.
	badForm := url.Values{"email": {"admin@poseidon.local"}, "password": {"wrong"}, "rd": {"/"}}
	for i := range localLoginMaxFailures {
		req := httptest.NewRequest(http.MethodPost, "/auth/login", strings.NewReader(badForm.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.RemoteAddr = "10.0.0.9:1234"
		rec = httptest.NewRecorder()
		h.HandleLogin(rec, req)
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("attempt %d = %d, want 401", i+1, rec.Code)
		}
	}
	blocked := httptest.NewRequest(http.MethodPost, "/auth/login", strings.NewReader(badForm.Encode()))
	blocked.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	blocked.RemoteAddr = "10.0.0.9:5678"
	rec = httptest.NewRecorder()
	h.HandleLogin(rec, blocked)
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("attempt %d = %d, want 429", localLoginMaxFailures+1, rec.Code)
	}
	now = now.Add(localLoginWindow + time.Second)
	okForm := url.Values{"email": {"admin@poseidon.local"}, "password": {password}, "rd": {"/"}}
	retry := httptest.NewRequest(http.MethodPost, "/auth/login", strings.NewReader(okForm.Encode()))
	retry.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	retry.RemoteAddr = "10.0.0.9:9999"
	rec = httptest.NewRecorder()
	h.HandleLogin(rec, retry)
	if rec.Code != http.StatusFound {
		t.Fatalf("login after rate-limit window = %d, want 302", rec.Code)
	}
}

// The rate limit keys on the hop the nearest proxy appended, never on a client-chosen leftmost one.
func TestClientIP(t *testing.T) {
	for _, tc := range []struct {
		name, remote string
		xff          []string
		want         string
	}{
		{"direct client ignores the header", "203.0.113.9:4000", []string{"198.51.100.1"}, "203.0.113.9"},
		{"private proxy: rightmost hop", "10.0.0.5:4000", []string{"1.2.3.4, 198.51.100.7"}, "198.51.100.7"},
		{"private proxy: last header wins", "10.0.0.5:4000", []string{"1.2.3.4", "198.51.100.8, "}, "198.51.100.8"},
		{"private proxy, no header", "10.0.0.5:4000", nil, "10.0.0.5"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := httptest.NewRequest(http.MethodPost, "/auth/login", nil)
			r.RemoteAddr = tc.remote
			for _, v := range tc.xff {
				r.Header.Add("X-Forwarded-For", v)
			}
			if got := clientIP(r); got != tc.want {
				t.Errorf("clientIP = %q, want %q", got, tc.want)
			}
		})
	}
}

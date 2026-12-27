package auth

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// Sign-in fails closed: no resolver, a failing one, or one that names nobody refuses the login.
func TestResolveUser(t *testing.T) {
	for _, tc := range []struct {
		name       string
		noFn       bool
		setID      string
		fnErr      error
		wantOK     bool
		wantStatus int
		wantText   string
	}{
		{name: "resolved", setID: "u-1", wantOK: true},
		{name: "no resolver", noFn: true, wantStatus: http.StatusServiceUnavailable},
		{name: "store error", fnErr: errors.New("db down"), wantStatus: http.StatusServiceUnavailable},
		{name: "no id", wantStatus: http.StatusServiceUnavailable},
		{name: "refusal shown", fnErr: &LoginRefusal{Message: "That email belongs to another account."},
			wantStatus: http.StatusForbidden, wantText: "That email belongs to another account."},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := &Handler{}
			if !tc.noFn {
				h.SetUserResolver(func(_ context.Context, issuer string, u *User) error {
					if issuer != "https://idp" {
						t.Errorf("issuer = %q", issuer)
					}
					u.ID = tc.setID
					return tc.fnErr
				})
			}
			rec := httptest.NewRecorder()
			u := &User{Sub: "abc", Email: "jordan@example.com"}
			ok := h.resolveUser(rec, httptest.NewRequest(http.MethodGet, "/auth/callback", nil), "https://idp", u)
			if ok != tc.wantOK {
				t.Fatalf("ok = %v, want %v", ok, tc.wantOK)
			}
			if !tc.wantOK && rec.Code != tc.wantStatus {
				t.Fatalf("status = %d, want %d", rec.Code, tc.wantStatus)
			}
			if !strings.Contains(rec.Body.String(), tc.wantText) {
				t.Fatalf("body lacks %q:\n%s", tc.wantText, rec.Body.String())
			}
		})
	}
}

func TestHandleLogoutMethodsAndHeaders(t *testing.T) {
	h := &Handler{config: Config{CookieSecret: []byte("test-secret")}}

	t.Run("GET renders non-mutating confirmation form with security headers", func(t *testing.T) {
		rec := httptest.NewRecorder()
		h.HandleLogout(rec, httptest.NewRequest(http.MethodGet, "/auth/logout", nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200", rec.Code)
		}
		if got := rec.Header().Get("X-Frame-Options"); got != "DENY" {
			t.Errorf("X-Frame-Options = %q, want DENY", got)
		}
		if got := rec.Header().Get("Content-Security-Policy"); got != "frame-ancestors 'none'" {
			t.Errorf("CSP = %q", got)
		}
		if len(rec.Result().Cookies()) != 0 {
			t.Errorf("GET /auth/logout must not mutate session cookies")
		}
		if !strings.Contains(rec.Body.String(), `<form method="post" action="/auth/logout">`) {
			t.Errorf("missing POST form:\n%s", rec.Body.String())
		}
	})

	t.Run("POST clears session and redirects", func(t *testing.T) {
		rec := httptest.NewRecorder()
		h.HandleLogout(rec, httptest.NewRequest(http.MethodPost, "/auth/logout", nil))
		if rec.Code != http.StatusFound || rec.Header().Get("Location") != "/auth/login" {
			t.Fatalf("status=%d loc=%q", rec.Code, rec.Header().Get("Location"))
		}
	})

	t.Run("DELETE rejected with 405", func(t *testing.T) {
		rec := httptest.NewRecorder()
		h.HandleLogout(rec, httptest.NewRequest(http.MethodDelete, "/auth/logout", nil))
		if rec.Code != http.StatusMethodNotAllowed {
			t.Fatalf("status = %d, want 405", rec.Code)
		}
	})
}

func TestParseClaimState(t *testing.T) {
	for _, tc := range []struct {
		raw  string
		want claimState
	}{
		{"", claimAbsent},
		{"null", claimAbsent},
		{`"yes"`, claimAbsent},
		{"true", claimTrue},
		{`"true"`, claimTrue},
		{"false", claimFalse},
		{`"false"`, claimFalse},
		{`"FALSE"`, claimFalse},
	} {
		t.Run(tc.raw, func(t *testing.T) {
			if got := parseClaimState(json.RawMessage(tc.raw)); got != tc.want {
				t.Fatalf("parseClaimState(%q) = %v, want %v", tc.raw, got, tc.want)
			}
		})
	}
}

package web

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/RapidataAI/poseidon-core/gateway/internal/auth"
	"github.com/RapidataAI/poseidon-core/gateway/internal/authz"
	"github.com/RapidataAI/poseidon-core/gateway/internal/authz/authztest"
)

// knownPeople reads each test person by the users.id testUserID derives from their email.
type knownPeople []string

func (k knownPeople) SubjectByID(_ context.Context, userID string) (authz.Subject, error) {
	for _, email := range k {
		if testUserID(email) == userID {
			return authz.Subject{Email: email}, nil
		}
	}
	return authz.Subject{}, nil
}

// rolePolicy binds each email to its roles, none included; testUserEmail and nobody else is a member.
func rolePolicy(roles map[string][]string) *authz.Service {
	known := knownPeople{testUserEmail}
	for email := range roles {
		known = append(known, email)
	}
	people := authztest.New(known)
	for email, r := range roles {
		people.SetRoles(email, r...)
	}
	s := people.Service()
	return &s
}

// AccessGate refuses people with no role on API and page routes while keeping /api/maintenance reachable.
func TestAccessGate(t *testing.T) {
	h := newTestHandler(t)
	h.authzPolicy = rolePolicy(map[string][]string{
		"viewer@example.com": {authz.RoleViewer},
		"member@example.com": {authz.RoleMember},
		"admin@example.com":  {authz.RoleAdmin},
		"nobody@example.com": nil,
	})
	gate := h.AccessGate(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) }))
	cases := []struct {
		email, path string
		status      int
		wantSubstr  string
	}{
		{"viewer@example.com", "/api/sidebar", http.StatusOK, ""},
		{"member@example.com", "/api/sessions", http.StatusOK, ""},
		{"admin@example.com", "/api/members", http.StatusOK, ""},
		{"nobody@example.com", "/api/sessions", http.StatusForbidden, `"error":"no_access"`},
		{"nobody@example.com", "/sessions/ves-x/", http.StatusForbidden, "does not have access"},
		{"nobody@example.com", "/api/maintenance", http.StatusOK, ""},
	}
	for _, tc := range cases {
		r := httptest.NewRequest(http.MethodGet, tc.path, nil)
		r = r.WithContext(auth.WithUser(r.Context(), &auth.User{ID: testUserID(tc.email), Email: tc.email}))
		rec := httptest.NewRecorder()
		gate.ServeHTTP(rec, r)
		if rec.Code != tc.status || (tc.wantSubstr != "" && !strings.Contains(rec.Body.String(), tc.wantSubstr)) {
			t.Errorf("%s %s: %d %q, want %d containing %q", tc.email, tc.path, rec.Code, rec.Body.String(), tc.status, tc.wantSubstr)
		}
	}
}

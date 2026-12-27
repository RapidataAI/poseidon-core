package web

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"

	"github.com/RapidataAI/poseidon-core/gateway/internal/auth"
	"github.com/RapidataAI/poseidon-core/gateway/internal/maintenance"
)

type oneAdmin string

func (a oneAdmin) Can(_ context.Context, userID string, _ moduleapi.Permission) bool {
	return userID == testUserID(string(a))
}

// While maintenance is on, the dashboard's API and pages answer everyone but admins with the
// notice; /api/maintenance stays open so the dashboard can show why.
func TestMaintenanceGate(t *testing.T) {
	h := newTestHandler(t)
	h.maintenance = maintenance.Fixed(maintenance.State{On: true, Message: "Moving."}, oneAdmin("riley@example.com"))
	gate := h.MaintenanceGate(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) }))
	cases := []struct {
		email, path string
		status      int
		body        string
	}{
		{"riley@example.com", "/api/sessions", http.StatusOK, ""},
		{"x@example.com", "/api/sessions", http.StatusServiceUnavailable, `{"error":"maintenance","message":"Moving."}`},
		{"x@example.com", "/sessions/ves-x/", http.StatusServiceUnavailable, "Moving."},
		{"", "/api/sidebar", http.StatusServiceUnavailable, `{"error":"maintenance","message":"Moving."}`},
		{"x@example.com", "/api/maintenance", http.StatusOK, ""},
	}
	for _, tc := range cases {
		r := httptest.NewRequest(http.MethodGet, tc.path, nil)
		if tc.email != "" {
			r = r.WithContext(auth.WithUser(r.Context(), &auth.User{ID: testUserID(tc.email), Email: tc.email}))
		}
		rec := httptest.NewRecorder()
		gate.ServeHTTP(rec, r)
		if got := strings.TrimSpace(rec.Body.String()); rec.Code != tc.status || got != tc.body {
			t.Errorf("%s %s: %d %q, want %d %q", tc.email, tc.path, rec.Code, got, tc.status, tc.body)
		}
	}
}

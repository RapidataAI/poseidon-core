package agentapi

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/RapidataAI/poseidon-core/gateway/internal/maintenance"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
	"github.com/RapidataAI/poseidon-core/pkg/sharedpolicy"
)

type oneAdmin string

func (a oneAdmin) Can(_ context.Context, email string, _ moduleapi.Permission) bool {
	return email == string(a)
}

// While maintenance is on, a non-admin's vessel can neither call /agent nor take a prompt or a
// new sibling, and an admin's keeps working.
func TestMaintenanceRefusesNonAdminVessels(t *testing.T) {
	h := newHarness(t,
		vesDashboardDedicated("ves-admin", "ves-admin-auth", "riley@example.com"),
		vesDashboardDedicated("ves-admin-shared", "ves-admin-shared-auth", "riley@example.com"),
		vesDashboardDedicated("ves-other", "ves-other-auth", "x@example.com"),
		sec("ves-admin-auth", "admin-token"), sec("ves-admin-shared-auth", "shared-token"), sec("ves-other-auth", "other-token"),
	)
	gate := maintenance.Fixed(maintenance.State{On: true, Message: "Moving."}, oneAdmin("riley@example.com")).Check
	h.auth.Paused, h.router.Paused = gate, gate
	h.auth.SharedPolicy = func(_ context.Context, vessel, _ string) (*sharedpolicy.Policy, error) {
		if vessel == "ves-admin-shared" {
			return sharedpolicy.ForTestShared(sharedpolicy.CapOrgRepoPR), nil
		}
		return sharedpolicy.Private(), nil
	}
	h.router.SharedVessel = func(_ context.Context, vessel, _ string) (bool, error) {
		return vessel == "ves-admin-shared", nil
	}
	ok := h.auth.Middleware(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) }))
	hot := h.auth.HotMiddleware(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) }))

	cases := []struct {
		vessel, token, owner string
		status               int
		spawnRefused         bool
	}{
		{"ves-admin", "admin-token", "riley@example.com", http.StatusOK, false},
		{"ves-admin-shared", "shared-token", "riley@example.com", http.StatusServiceUnavailable, false},
		{"ves-other", "other-token", "x@example.com", http.StatusServiceUnavailable, true},
	}
	for _, tc := range cases {
		for _, mw := range []http.Handler{ok, hot} {
			r := httptest.NewRequest(http.MethodPost, "/agent/chat/stream", nil)
			r.Header.Set("Authorization", "Bearer "+tc.token)
			r.Header.Set(VesselHeader, tc.vessel)
			rec := httptest.NewRecorder()
			mw.ServeHTTP(rec, r)
			if rec.Code != tc.status {
				t.Errorf("%s: /agent answered %d %s, want %d", tc.vessel, rec.Code, rec.Body, tc.status)
			}
		}

		refused := tc.status != http.StatusOK
		err := h.router.EnqueuePrompt(context.Background(), tc.vessel, "go on", "chat")
		if got := errors.Is(err, moduleapi.ErrMaintenance); got != refused {
			t.Errorf("%s: EnqueuePrompt = %v, want refused %v", tc.vessel, err, refused)
		}
		_, err = h.router.SpawnCliVessel(context.Background(), moduleapi.Person{ID: tc.owner, Email: tc.owner})
		if got := errors.Is(err, moduleapi.ErrMaintenance); got != tc.spawnRefused {
			t.Errorf("%s: SpawnCliVessel = %v, want refused %v", tc.vessel, err, tc.spawnRefused)
		}
	}
}

package agentapi

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/RapidataAI/poseidon-core/pkg/sharedpolicy"
)

func TestCheckSharedRoute(t *testing.T) {
	t.Parallel()
	none := sharedpolicy.ForTestShared()
	for _, tc := range []struct {
		name   string
		pol    *sharedpolicy.Policy
		method string
		path   string
		want   bool
	}{
		{"private allows everything", sharedpolicy.Private(), http.MethodPost, "/agent/memory", true},
		{"lifecycle snapshot allowed", none, http.MethodPost, "/agent/snapshot", true},
		{"GET secrets allowed (handler filters)", none, http.MethodGet, "/agent/secrets", true},
		{"PUT secrets/user denied even with personal-secrets", sharedpolicy.ForTestShared(sharedpolicy.CapPersonalSecrets), http.MethodPut, "/agent/secrets/user/K", false},
		{"DELETE secrets/org denied", none, http.MethodDelete, "/agent/secrets/org/K", false},
		{"GET packs/user denied without personal-packs", none, http.MethodGet, "/agent/packs/user/u1", false},
		{"GET packs/user allowed with personal-packs", sharedpolicy.ForTestShared(sharedpolicy.CapPersonalPacks), http.MethodGet, "/agent/packs/user/u1", true},
		{"POST packs/user always denied", sharedpolicy.ForTestShared(sharedpolicy.CapPersonalPacks), http.MethodPost, "/agent/packs/user/u1", false},
		{"dot-segment traversal to packs/user denied", none, http.MethodGet, "/agent/packs/org/../user/u1", false},
		{"POST packs/org admitted (handler forces proposal)", none, http.MethodPost, "/agent/packs/org/acme", true},
		{"GET sidebar rules admitted", none, http.MethodGet, "/agent/sidebar/rules", true},
		{"PUT sidebar rules denied", none, http.MethodPut, "/agent/sidebar/rules", false},
		{"out-of-tree route passes through", none, http.MethodGet, "/agent/custom-ext", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got, _ := checkSharedRoute(tc.pol, tc.method, tc.path); got != tc.want {
				t.Fatalf("checkSharedRoute(%s %s) = %v, want %v", tc.method, tc.path, got, tc.want)
			}
		})
	}
}

func TestAuthenticatorSharedGateReturns403(t *testing.T) {
	t.Parallel()
	v := ves("ves-gate", "tok-sec")
	v.Spec.OwnerID = "u1"
	h := newHarness(t, v, sec("tok-sec", "tok"))
	h.auth.SharedPolicy = func(context.Context, string, string) (*sharedpolicy.Policy, error) {
		return sharedpolicy.ForTestShared(sharedpolicy.CapOrgRepoPR), nil
	}
	called := false
	mw := h.auth.Middleware(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		called = true
		w.WriteHeader(http.StatusOK)
	}))
	r := httptest.NewRequest(http.MethodPut, "/agent/sidebar/rules", nil)
	r.Header.Set("Authorization", "Bearer tok")
	r.Header.Set(VesselHeader, "ves-gate")
	rec := httptest.NewRecorder()
	mw.ServeHTTP(rec, r)
	if rec.Code != http.StatusForbidden || called {
		t.Fatalf("code=%d called=%v, want 403 and handler uncalled", rec.Code, called)
	}
}

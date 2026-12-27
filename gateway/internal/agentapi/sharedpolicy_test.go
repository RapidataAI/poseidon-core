package agentapi

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/RapidataAI/poseidon-core/gateway/internal/chatstore"
	"github.com/RapidataAI/poseidon-core/pkg/sharedpolicy"
)

type fakeSharedPolicyStore struct {
	state chatstore.SharedPolicyState
	err   error
}

func (f *fakeSharedPolicyStore) VesselSharedPolicyState(context.Context, string, string) (chatstore.SharedPolicyState, error) {
	return f.state, f.err
}

func TestResolveSharedPolicy(t *testing.T) {
	t.Parallel()
	org := sharedpolicy.DefaultOrgConfig(append(sharedpolicy.CoreCapabilities(), sharedpolicy.Capability{Key: "message", Ceiling: true}))
	for _, tc := range []struct {
		name, owner string
		state       chatstore.SharedPolicyState
		storeErr    error
		wantErr     bool
		wantShared  bool
		wantAllowed map[string]bool
	}{
		{"missing owner denies all", "", chatstore.SharedPolicyState{}, nil, false, true,
			map[string]bool{sharedpolicy.CapOrgRepoPR: false, "write-runs": false}},
		{"private vessel", "u1", chatstore.SharedPolicyState{}, nil, false, false,
			map[string]bool{sharedpolicy.CapPersonalSecrets: true, "mcp:gmail": true}},
		{"shared merges overrides", "u1",
			chatstore.SharedPolicyState{Shared: true, UserPolicy: []byte(`{"message":true,"mcp:slack":true}`), VesselPolicy: []byte(`{"message":false}`)},
			nil, false, true, map[string]bool{sharedpolicy.CapOrgRepoPR: true, "message": false, "mcp:slack": true}},
		{"owner mismatch ignores stale vessel overrides", "u2",
			chatstore.SharedPolicyState{Shared: true, VesselOwnerMismatch: true, VesselPolicy: []byte(`{"message":true,"mcp:gmail":true}`)},
			nil, false, true, map[string]bool{sharedpolicy.CapOrgRepoPR: true, "message": false, "mcp:gmail": false}},
		{"corrupt jsonb fails closed", "u1", chatstore.SharedPolicyState{Shared: true, UserPolicy: []byte(`{"message":null}`)}, nil, true, false, nil},
		{"store error fails closed", "u1", chatstore.SharedPolicyState{}, errors.New("db down"), true, false, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			store := &fakeSharedPolicyStore{state: tc.state, err: tc.storeErr}
			pol, err := ResolveSharedPolicy(org, store)(context.Background(), "ves-1", tc.owner)
			if (err != nil) != tc.wantErr {
				t.Fatalf("err = %v, wantErr = %v", err, tc.wantErr)
			}
			if tc.wantErr {
				return
			}
			if pol.Shared() != tc.wantShared {
				t.Fatalf("shared=%v (want %v)", pol.Shared(), tc.wantShared)
			}
			for k, want := range tc.wantAllowed {
				if got := pol.Allowed(k); got != want {
					t.Errorf("Allowed(%q) = %v, want %v", k, got, want)
				}
			}
		})
	}
}

func TestAuthenticatorSharedPolicyMiddleware(t *testing.T) {
	t.Parallel()
	v := ves("ves-pol", "tok-sec")
	v.Spec.OwnerID = "u1"
	h := newHarness(t, v, sec("tok-sec", "tok"))
	req := func(path string) *http.Request {
		r := httptest.NewRequest(http.MethodGet, path, nil)
		r.Header.Set("Authorization", "Bearer tok")
		r.Header.Set(VesselHeader, "ves-pol")
		return r
	}
	h.auth.SharedPolicy = nil
	ok := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
	rec := httptest.NewRecorder()
	h.auth.Middleware(ok).ServeHTTP(rec, req("/agent/snapshot"))
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("nil resolver on Middleware = %d, want 503", rec.Code)
	}
	rec = httptest.NewRecorder()
	h.auth.HotMiddleware(ok).ServeHTTP(rec, req("/agent/chat/stream"))
	if rec.Code != http.StatusOK {
		t.Fatalf("HotMiddleware with nil resolver = %d, want 200", rec.Code)
	}
	want := sharedpolicy.DefaultOrgConfig(sharedpolicy.CoreCapabilities()).Resolve(nil, nil)
	h.auth.SharedPolicy = func(context.Context, string, string) (*sharedpolicy.Policy, error) { return want, nil }
	var got *sharedpolicy.Policy
	rec = httptest.NewRecorder()
	h.auth.Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = SharedPolicyFromContext(r.Context())
		w.WriteHeader(http.StatusOK)
	})).ServeHTTP(rec, req("/agent/snapshot"))
	if rec.Code != http.StatusOK || got != want {
		t.Fatalf("code=%d got=%v want=%v", rec.Code, got, want)
	}
}

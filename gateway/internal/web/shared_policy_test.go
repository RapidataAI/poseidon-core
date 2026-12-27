package web

import (
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"
	"github.com/RapidataAI/poseidon-core/gateway/internal/authz"
	"github.com/RapidataAI/poseidon-core/gateway/internal/chatstore"
	"github.com/RapidataAI/poseidon-core/pkg/sharedpolicy"
)

type fakeSharedPolicyStore struct {
	users, vessels map[string]map[string]bool
	vesselOwners   map[string]string
	shared         map[string]bool
	denyUpdate     bool
}

func (f *fakeSharedPolicyStore) UserSharedPolicy(_ context.Context, u string) (map[string]bool, error) {
	return maps.Clone(f.users[u]), nil
}
func (f *fakeSharedPolicyStore) SetUserSharedPolicy(_ context.Context, u string, m map[string]bool) error {
	if f.users == nil {
		f.users = map[string]map[string]bool{}
	}
	f.users[u] = maps.Clone(m)
	return nil
}
func (f *fakeSharedPolicyStore) SetVesselSharedPolicy(_ context.Context, v, owner string, m map[string]bool) (bool, error) {
	if f.denyUpdate || (f.vesselOwners[v] != "" && f.vesselOwners[v] != owner) {
		return false, nil
	}
	if f.vessels == nil {
		f.vessels = map[string]map[string]bool{}
	}
	f.vessels[v] = maps.Clone(m)
	return true, nil
}
func (f *fakeSharedPolicyStore) VesselSharedPolicyState(_ context.Context, v, owner string) (chatstore.SharedPolicyState, error) {
	ub, _ := json.Marshal(f.users[owner])
	vb, _ := json.Marshal(f.vessels[v])
	dbOwner := f.vesselOwners[v]
	return chatstore.SharedPolicyState{
		Shared: f.shared[v], VesselOwnerMismatch: dbOwner != "" && dbOwner != owner,
		VesselPolicy: vb, UserPolicy: ub,
	}, nil
}
func (f *fakeSharedPolicyStore) VesselOwnerID(_ context.Context, v string) (string, bool, error) {
	id, ok := f.vesselOwners[v]
	return id, ok, nil
}

// withMessageSetting is the org config with the splits module's bare "message" setting, as a deployment running it has.
func withMessageSetting() sharedpolicy.OrgConfig {
	return sharedpolicy.DefaultOrgConfig(append(sharedpolicy.CoreCapabilities(),
		sharedpolicy.Capability{Key: "message", Module: "splits", Title: "Cross-session messages", Ceiling: true}))
}

func TestUserSharedPolicyEndpoint(t *testing.T) {
	h := newTestHandler(t)
	h.sharedPolicy = withMessageSetting()
	h.sharedStore = &fakeSharedPolicyStore{}
	h.sharedModuleCaps = func() []sharedpolicy.Capability {
		return []sharedpolicy.Capability{{Key: "module:notes.publish", Module: "notes", Title: "Publish notes"}}
	}

	rr := httptest.NewRecorder()
	h.HandleUserSharedPolicy(rr, httptest.NewRequest(http.MethodGet, "/api/user/shared-policy", nil))
	if rr.Code != http.StatusUnauthorized {
		t.Fatalf("unauth = %d, want 401", rr.Code)
	}

	do := func(method, body string) *httptest.ResponseRecorder {
		rr := httptest.NewRecorder()
		req := authed(httptest.NewRequest(method, "/api/user/shared-policy", strings.NewReader(body)), testUserSub, testUserEmail)
		h.HandleUserSharedPolicy(rr, req)
		return rr
	}
	var resp sharedPolicyResponse
	if rr = do(http.MethodGet, ""); rr.Code != http.StatusOK || json.Unmarshal(rr.Body.Bytes(), &resp) != nil ||
		!resp.Effective[sharedpolicy.CapOrgRepoPR] || resp.Effective["message"] ||
		len(resp.ModuleCapabilities) != 1 || !resp.Ceiling["module:notes.publish"] || resp.Effective["module:notes.publish"] {
		t.Fatalf("GET = %d %s", rr.Code, rr.Body.String())
	}

	for _, bad := range []string{
		`{"overrides":{"unknown":true}}`, `{"overrides":{"mcp:*":true}}`, `{"overrides":{"mcp:changes":true}}`, `{"overrides":{"module:*":true}}`,
		`{"overrides":{"personal-secrets":true}}`, `{"overrides":{}}`, `{"overrides":{"message":true},"extra":1}`,
	} {
		if rr = do(http.MethodPatch, bad); rr.Code != http.StatusBadRequest {
			t.Fatalf("PATCH %s = %d, want 400", bad, rr.Code)
		}
	}

	if rr = do(http.MethodPatch, `{"overrides":{"message":true,"mcp:gdrive":true,"module:notes.publish":true}}`); rr.Code != http.StatusOK {
		t.Fatalf("PATCH valid = %d %s", rr.Code, rr.Body.String())
	}
	_ = json.Unmarshal(rr.Body.Bytes(), &resp)
	if !resp.Effective["message"] || !resp.Overrides["mcp:gdrive"] || !resp.Effective["module:notes.publish"] {
		t.Fatalf("after patch = %+v", resp)
	}
	if rr = do(http.MethodPatch, `{"overrides":{"message":null}}`); rr.Code != http.StatusOK {
		t.Fatalf("PATCH clear = %d %s", rr.Code, rr.Body.String())
	}
	resp = sharedPolicyResponse{}
	_ = json.Unmarshal(rr.Body.Bytes(), &resp)
	if _, exists := resp.Overrides["message"]; exists || resp.Effective["message"] {
		t.Fatalf("after clear = %+v", resp)
	}
}

func TestSessionSharedPolicyOwnerOnly(t *testing.T) {
	ownerID := testUserID(testUserEmail)
	v := poseidonv1alpha1.Vessel{
		ObjectMeta: metav1.ObjectMeta{Name: "ves-live", Namespace: "poseidon"},
		Spec:       poseidonv1alpha1.VesselSpec{OwnerID: ownerID, OwnerEmail: testUserEmail},
	}
	h := newTestHandler(t, v)
	h.sharedPolicy = withMessageSetting()
	store := &fakeSharedPolicyStore{
		users:        map[string]map[string]bool{ownerID: {"message": true}},
		vesselOwners: map[string]string{"ves-live": ownerID, "ves-db-only": ownerID},
		shared:       map[string]bool{"ves-live": true},
	}
	h.sharedStore = store
	adminPol := rolePolicy(map[string][]string{"admin@example.com": {authz.RoleAdmin}})
	h.authzPolicy = adminPol
	h.access.Policy = *adminPol

	do := func(method, path, sub, email, body string) *httptest.ResponseRecorder {
		rr := httptest.NewRecorder()
		h.HandleSessions(rr, authed(httptest.NewRequest(method, path, strings.NewReader(body)), sub, email))
		return rr
	}

	if rr := do(http.MethodGet, "/api/sessions/ves-live/shared-policy", testUserSub, testUserEmail, ""); rr.Code != http.StatusOK {
		t.Fatalf("owner GET = %d %s", rr.Code, rr.Body.String())
	}
	rr := do(http.MethodPatch, "/api/sessions/ves-live/shared-policy", testUserSub, testUserEmail,
		`{"overrides":{"mcp:gdrive":true,"message":false}}`)
	var resp sharedPolicyResponse
	if rr.Code != http.StatusOK || json.Unmarshal(rr.Body.Bytes(), &resp) != nil ||
		resp.Effective["message"] || !resp.UserOverrides["message"] || !resp.Overrides["mcp:gdrive"] {
		t.Fatalf("owner PATCH = %d %s", rr.Code, rr.Body.String())
	}

	// Collaborators and admins (non-owners) are always refused.
	for _, c := range []struct{ sub, email string }{{"auth0|bob", "bob@example.com"}, {"auth0|admin", "admin@example.com"}} {
		for _, m := range []string{http.MethodGet, http.MethodPatch} {
			if rr = do(m, "/api/sessions/ves-live/shared-policy", c.sub, c.email, `{"overrides":{"message":false}}`); rr.Code != http.StatusForbidden {
				t.Fatalf("%s %s = %d, want 403", c.sub, m, rr.Code)
			}
		}
	}
	if rr = do(http.MethodPost, "/api/sessions/ves-live/shared-policy", testUserSub, testUserEmail, `{}`); rr.Code != http.StatusMethodNotAllowed || rr.Header().Get("Allow") != "GET, PATCH" {
		t.Fatalf("POST = %d Allow=%q, want 405 GET, PATCH", rr.Code, rr.Header().Get("Allow"))
	}
	if rr = do(http.MethodGet, "/api/sessions/ves-db-only/shared-policy", testUserSub, testUserEmail, ""); rr.Code != http.StatusOK {
		t.Fatalf("db-only owner = %d, want 200", rr.Code)
	}
	if rr = do(http.MethodGet, "/api/sessions/ves-db-only/shared-policy", "auth0|admin", "admin@example.com", ""); rr.Code != http.StatusForbidden {
		t.Fatalf("db-only admin = %d, want 403", rr.Code)
	}
	if rr = do(http.MethodGet, "/api/sessions/ves-missing/shared-policy", testUserSub, testUserEmail, ""); rr.Code != http.StatusNotFound {
		t.Fatalf("missing vessel = %d, want 404", rr.Code)
	}
	store.denyUpdate = true
	if rr = do(http.MethodPatch, "/api/sessions/ves-live/shared-policy", testUserSub, testUserEmail, `{"overrides":{"message":true}}`); rr.Code != http.StatusForbidden {
		t.Fatalf("concurrent transfer = %d, want 403", rr.Code)
	}
}

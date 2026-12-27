package agentapi

import (
	"net/http"
	"net/http/httptest"
	"testing"

	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
)

func TestAProfiledVesselReachesOnlyItsRoutes(t *testing.T) {
	research := moduleapi.Profile{Name: "research-readonly", Web: true,
		Routes: []string{"GET /agent/notes", "POST /agent/notes/proposals"}}
	full, scoped, orphan := ves("full", "full-auth"), ves("scoped", "scoped-auth"), ves("orphan", "orphan-auth")
	pinned := ves("pinned", "pinned-auth")
	scoped.Spec.Profile, orphan.Spec.Profile, pinned.Spec.Profile = research.Name, "gone-module-x", research.Name
	pinned.Spec.Snapshot = &poseidonv1alpha1.Snapshot{Profile: &poseidonv1alpha1.SnapshotProfile{
		Name: research.Name, Web: true, MCP: []string{"gmail"}, Secrets: []string{"SERP_KEY"}}}
	h := newHarness(t, full, scoped, orphan, pinned,
		sec("full-auth", "f"), sec("scoped-auth", "s"), sec("orphan-auth", "o"), sec("pinned-auth", "p"))
	h.auth.Profile = func(name string) (moduleapi.Profile, bool) { return research, name == research.Name }
	var seen moduleapi.Profile
	served := h.auth.Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = ProfileFromContext(r.Context())
	}))
	for _, tc := range []struct {
		vessel, token, method, path string
		want                        int
	}{
		{"full", "f", http.MethodPost, "/agent/secrets", http.StatusOK},
		{"scoped", "s", http.MethodGet, "/agent/notes/timeline/x", http.StatusOK},
		{"scoped", "s", http.MethodPost, "/agent/notes/proposals", http.StatusOK},
		{"scoped", "s", http.MethodPost, "/agent/chat/stream", http.StatusOK},
		{"scoped", "s", http.MethodPatch, "/agent/notes/people/x", http.StatusForbidden},
		{"scoped", "s", http.MethodGet, "/agent/secrets", http.StatusForbidden},
		{"scoped", "s", http.MethodPost, "/agent/mcp/gmail", http.StatusForbidden},
		{"scoped", "s", http.MethodPost, "/agent/snapshot", http.StatusForbidden},
		{"scoped", "s", http.MethodGet, "/agent/vessels", http.StatusForbidden},
		{"scoped", "s", http.MethodGet, "/agent/packs/org/example@14", http.StatusOK},
		{"scoped", "s", http.MethodPost, "/agent/packs/org/example", http.StatusForbidden},
		{"orphan", "o", http.MethodGet, "/agent/notes/people", http.StatusForbidden},
		{"orphan", "o", http.MethodPost, "/agent/events", http.StatusOK},
		{"pinned", "p", http.MethodGet, "/agent/secrets", http.StatusOK},
		{"pinned", "p", http.MethodPut, "/agent/secrets", http.StatusForbidden},
		{"pinned", "p", http.MethodPut, "/agent/secrets/user/SERP_KEY", http.StatusForbidden},
		{"pinned", "p", http.MethodPost, "/agent/mcp/gmail", http.StatusOK},
		{"pinned", "p", http.MethodPost, "/agent/mcp/slack", http.StatusForbidden},
	} {
		r := httptest.NewRequest(tc.method, tc.path, nil)
		r.Header.Set("Authorization", "Bearer "+tc.token)
		r.Header.Set(VesselHeader, tc.vessel)
		w := httptest.NewRecorder()
		served.ServeHTTP(w, r)
		if w.Code != tc.want {
			t.Errorf("%s %s %s = %d; want %d", tc.vessel, tc.method, tc.path, w.Code, tc.want)
		}
		if tc.vessel == "scoped" && tc.want == http.StatusOK && !seen.Web {
			t.Errorf("%s %s: the handler did not see the vessel's profile", tc.method, tc.path)
		}
	}
}

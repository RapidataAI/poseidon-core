package moduleapi

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/RapidataAI/poseidon-core/pkg/sharedpolicy"
)

func TestRefuseUnlessAllowed(t *testing.T) {
	ok := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) })
	for _, tc := range []struct {
		name   string
		viewer *Viewer
		code   int
	}{
		{"private", &Viewer{Surface: SurfaceAgent, SharedPolicy: sharedpolicy.Private()}, http.StatusNoContent},
		{"shared", &Viewer{Surface: SurfaceAgent, SharedPolicy: sharedpolicy.ForTestShared("splits")}, http.StatusForbidden},
		{"shared and allowed", &Viewer{Surface: SurfaceAgent, SharedPolicy: sharedpolicy.ForTestShared("module:x.mint")},
			http.StatusNoContent},
		{"unresolved", &Viewer{Surface: SurfaceAgent}, http.StatusForbidden},
		{"no viewer", nil, http.StatusForbidden},
	} {
		r := httptest.NewRequest(http.MethodGet, "/agent/x/token", nil)
		if tc.viewer != nil {
			r = r.WithContext(WithViewer(r.Context(), *tc.viewer))
		}
		w := httptest.NewRecorder()
		refuseUnlessAllowed("module:x.mint", ok).ServeHTTP(w, r)
		if w.Code != tc.code {
			t.Errorf("%s = %d %s, want %d", tc.name, w.Code, w.Body, tc.code)
		}
	}
	m := Manifest{Shared: SharedRoutes{Gated: map[string]string{"GET /agent/x/token": "mint"}, Checked: []string{"/agent/x/scopes"},
		Allowed: []string{"GET /agent/x/list"}, AllowedUnder: map[string]string{"/agent/x/cards/": "board cards"}}}
	for pattern, want := range map[string]string{
		"GET /agent/x/token":   "gated",
		"/agent/x/token":       "",
		"POST /agent/x/token":  "",
		"/agent/x/scopes":      "checked",
		"POST /agent/x/scopes": "checked",
		"/agent/x/scopes/a":    "",
		"GET /agent/x/list":    "allowed",
		"POST /agent/x/list":   "",
		"POST /agent/x/cards":  "allowed",
		"GET /agent/x/cards/1": "allowed",
		"GET /agent/x/cardsx":  "",
	} {
		if got := m.Shared.Verdict(pattern); got != want {
			t.Errorf("Verdict(%q) = %q, want %q", pattern, got, want)
		}
	}
}

package memory

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
	"github.com/RapidataAI/poseidon-core/pkg/sharedpolicy"
)

// A shared session reads its owner's memory only with personal-memory on, and never writes it.
func TestSharedSessionsOnlyReadMemory(t *testing.T) {
	none := sharedpolicy.ForTestShared()
	reads := sharedpolicy.ForTestShared(sharedMemory)
	for _, tc := range []struct {
		name   string
		pol    *sharedpolicy.Policy
		method string
		want   int
	}{
		{"private writes", sharedpolicy.Private(), http.MethodPost, http.StatusOK},
		{"shared read without personal-memory", none, http.MethodGet, http.StatusForbidden},
		{"shared read with personal-memory", reads, http.MethodGet, http.StatusOK},
		{"shared write with personal-memory", reads, http.MethodPost, http.StatusForbidden},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ok := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
			r := httptest.NewRequest(tc.method, route, nil)
			r = r.WithContext(moduleapi.WithViewer(r.Context(), moduleapi.Viewer{Surface: moduleapi.SurfaceAgent, SharedPolicy: tc.pol}))
			rec := httptest.NewRecorder()
			sharedOwnerOnly(ok).ServeHTTP(rec, r)
			if rec.Code != tc.want || (tc.want == http.StatusForbidden && !strings.Contains(rec.Body.String(), `"shared_vessel"`)) {
				t.Fatalf("answered %d %s, want %d (a refusal poseidon-init reads as shared_vessel)", rec.Code, rec.Body, tc.want)
			}
		})
	}
}

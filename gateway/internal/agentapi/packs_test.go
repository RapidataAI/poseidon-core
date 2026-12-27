package agentapi

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"
)

func TestHandleBundle_Guards(t *testing.T) {
	h := &PacksHandler{}
	unpinned := &poseidonv1alpha1.Vessel{}
	for _, tc := range []struct {
		path string
		v    *poseidonv1alpha1.Vessel
		want int
	}{
		{"/agent/packs", nil, http.StatusUnauthorized},
		{"/agent/packs", unpinned, http.StatusServiceUnavailable},
	} {
		r := httptest.NewRequest(http.MethodGet, tc.path, nil)
		if tc.v != nil {
			r = r.WithContext(context.WithValue(r.Context(), vesselContextKey{}, tc.v))
		}
		w := httptest.NewRecorder()
		h.HandleBundle(w, r)
		if w.Code != tc.want {
			t.Errorf("%s: %d, want %d", tc.path, w.Code, tc.want)
		}
	}
}

func TestHandleFiles_RefusesAProfiledVessel(t *testing.T) {
	h := &PacksHandler{}
	v := &poseidonv1alpha1.Vessel{Spec: poseidonv1alpha1.VesselSpec{Profile: "research-readonly"}}
	r := httptest.NewRequest(http.MethodGet, "/agent/packs/org/example", nil)
	w := httptest.NewRecorder()
	h.HandleFiles(w, r.WithContext(context.WithValue(r.Context(), vesselContextKey{}, v)))
	if w.Code != http.StatusForbidden {
		t.Errorf("GET newest files as a profiled vessel = %d; want 403", w.Code)
	}
}

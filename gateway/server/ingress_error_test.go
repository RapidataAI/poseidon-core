package server

import (
	"net/http/httptest"
	"testing"
)

// Envoy Gateway redirects 502-504 internally to the wake path.
func TestIsIngressErrorReplay(t *testing.T) {
	for _, tc := range []struct {
		path string
		want bool
	}{
		{"/__poseidon/wake", true},
		{"/deep/link", false},
		{"/health", false},
		{"/__poseidon/paste", false},
		{"/api/sessions", false},
	} {
		r := httptest.NewRequest("GET", tc.path, nil)
		if got := isIngressErrorReplay(r); got != tc.want {
			t.Errorf("isIngressErrorReplay(%s) = %v, want %v", tc.path, got, tc.want)
		}
	}
}

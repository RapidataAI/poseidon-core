package moduleapi

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// A sidecar route answers 401 with the authenticator's reason, and otherwise sees only the
// caller the authenticator named, whatever Viewer the request carried before.
func TestSidecarHandler(t *testing.T) {
	auth := func(r *http.Request) (SidecarCaller, error) {
		switch r.Header.Get("Authorization") {
		case "Bearer runner":
			return SidecarCaller{Vessel: "session-x"}, nil
		case "Bearer run-pod":
			return SidecarCaller{RunPod: "run-7-1"}, nil
		case "Bearer blank":
			return SidecarCaller{Vessel: " "}, nil
		case "Bearer review-down":
			return SidecarCaller{}, fmt.Errorf("token review failed: %w", ErrSidecarAuthUnavailable)
		}
		return SidecarCaller{}, errors.New("invalid token")
	}
	var got Viewer
	h := SidecarHandler(auth, http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		got, _ = ViewerFromContext(r.Context())
	}))
	call := func(token string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodPost, "/runner/claim", nil)
		r.Header.Set("Authorization", "Bearer "+token)
		r = r.WithContext(WithViewer(r.Context(), Viewer{Surface: SurfaceAgent, Vessel: "someone-else"}))
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}
	if w := call("agent"); w.Code != http.StatusUnauthorized || strings.TrimSpace(w.Body.String()) != "invalid token" {
		t.Fatalf("wrong token = %d %q", w.Code, w.Body)
	}
	if w := call("review-down"); w.Code != http.StatusServiceUnavailable {
		t.Fatalf("a credential that cannot be checked = %d, want 503", w.Code)
	}
	if w := call("blank"); w.Code != http.StatusUnauthorized {
		t.Fatalf("an authenticator naming no vessel = %d, want 401", w.Code)
	}
	if w := call("runner"); w.Code != http.StatusOK || got != (Viewer{Surface: SurfaceSidecar, Vessel: "session-x"}) {
		t.Fatalf("runner token = %d, viewer %+v", w.Code, got)
	}
	if w := call("run-pod"); w.Code != http.StatusOK || got != (Viewer{Surface: SurfaceSidecar, RunPod: "run-7-1"}) {
		t.Fatalf("run pod token = %d, viewer %+v", w.Code, got)
	}
	defer func() {
		if recover() == nil {
			t.Fatal("a sidecar route without an authenticator was accepted")
		}
	}()
	SidecarHandler(nil, http.NotFoundHandler())
}

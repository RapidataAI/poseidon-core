package web

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"
	"github.com/RapidataAI/poseidon-core/gateway/internal/auth"
	"github.com/RapidataAI/poseidon-core/pkg/vesselspec"
)

func TestHandleIngressErrorAuthAndTitle(t *testing.T) {
	ssoOff := false
	for _, tc := range []struct {
		name      string
		host      string
		user      *auth.User
		allow     bool
		gateErr   error
		wantCode  int
		wantWake  bool
		wantTouch bool
		wantTitle bool
	}{
		{"authorized main host wakes with title", "ves-a.poseidon.example", &auth.User{ID: testUserID("a@example.com"), Email: "a@example.com"}, true, nil, http.StatusServiceUnavailable, true, true, true},
		{"unauthorized main host gets 403", "ves-a.poseidon.example", &auth.User{ID: testUserID("b@example.com"), Email: "b@example.com"}, false, nil, http.StatusForbidden, false, false, false},
		{"forged unauthed main host gets 503", "ves-a.poseidon.example", nil, false, nil, http.StatusServiceUnavailable, false, false, false},
		{"gate error fails closed with 503", "ves-a.poseidon.example", &auth.User{ID: testUserID("a@example.com"), Email: "a@example.com"}, false, errors.New("db"), http.StatusServiceUnavailable, false, false, false},
		{"anonymous recording gets title-less wake without touch", "recording.ves-a.poseidon.example", nil, false, nil, http.StatusServiceUnavailable, true, false, false},
		{"unshared teammate recording gets title-less wake without touch", "recording.ves-a.poseidon.example", &auth.User{ID: testUserID("b@example.com"), Email: "b@example.com"}, false, nil, http.StatusServiceUnavailable, true, false, false},
		{"unauthed code sso exposure gets 503", "code.ves-a.poseidon.example", nil, false, nil, http.StatusServiceUnavailable, false, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			v := poseidonv1alpha1.Vessel{
				ObjectMeta: metav1.ObjectMeta{Name: "ves-a", Namespace: "poseidon"},
				Spec: poseidonv1alpha1.VesselSpec{
					ExposedPorts: []poseidonv1alpha1.ExposedPort{{Name: "recording", Port: 8930, SSO: &ssoOff}},
				},
				Status: poseidonv1alpha1.VesselStatus{Phase: poseidonv1alpha1.VesselPhaseSleeping, Summary: "Secret roadmap"},
			}
			h, _ := newWebTest(t, withVesselStatus(), withObjects(&v), withTestDomain())
			h.baseDomain = "poseidon.example"
			h.wakeUser = func(*http.Request) (*auth.User, bool) { return tc.user, tc.user != nil }
			h.wakeGate = func(context.Context, string, string, string) (bool, error) { return tc.allow, tc.gateErr }
			req := httptest.NewRequest(http.MethodGet, WakePath, nil)
			req.Host = tc.host
			rr := httptest.NewRecorder()
			h.HandleIngressError(rr, req)
			if rr.Code != tc.wantCode {
				t.Fatalf("status = %d, want %d", rr.Code, tc.wantCode)
			}
			if gotWake := rr.Header().Get("X-Poseidon-Wake") == "1"; gotWake != tc.wantWake {
				t.Errorf("X-Poseidon-Wake = %v, want %v", gotWake, tc.wantWake)
			}
			if gotTitle := strings.Contains(rr.Body.String(), "Secret roadmap"); gotTitle != tc.wantTitle {
				t.Errorf("title disclosed = %v, want %v", gotTitle, tc.wantTitle)
			}
			var stored poseidonv1alpha1.Vessel
			if err := h.k8s.Get(context.Background(), client.ObjectKey{Namespace: "poseidon", Name: "ves-a"}, &stored); err != nil {
				t.Fatal(err)
			}
			if gotTouch := stored.Status.LastActivityTime != nil; gotTouch != tc.wantTouch {
				t.Errorf("touched = %v, want %v", gotTouch, tc.wantTouch)
			}
		})
	}
}

func TestProxyAndIngressErrorBlockReassignedVessel(t *testing.T) {
	ctx := context.Background()
	started := metav1.NewTime(time.Now().Add(-time.Minute).UTC().Truncate(time.Second))
	staleStamp := vesselspec.CredentialChangedAtValue(time.Now(), &started)

	cases := []struct {
		name        string
		phase       poseidonv1alpha1.VesselPhase
		annotations map[string]string
		wantCode    int
	}{
		{
			name:        "needs owner credential",
			phase:       poseidonv1alpha1.VesselPhaseSleeping,
			annotations: map[string]string{vesselspec.NeedsOwnerCredentialAnnotation: "true"},
			wantCode:    http.StatusConflict,
		},
		{
			name:        "stale running pod",
			phase:       poseidonv1alpha1.VesselPhaseRunning,
			annotations: map[string]string{vesselspec.CredentialChangedAtAnnotation: staleStamp},
			wantCode:    http.StatusServiceUnavailable,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			v := &poseidonv1alpha1.Vessel{
				ObjectMeta: metav1.ObjectMeta{Name: "ves-a", Namespace: "poseidon", Annotations: tc.annotations},
				Spec:       poseidonv1alpha1.VesselSpec{OwnerID: testUserID("bob@example.com"), OwnerEmail: "bob@example.com"},
				Status:     poseidonv1alpha1.VesselStatus{Phase: tc.phase, StartTime: &started, URL: "https://ves-a.poseidon.example"},
			}
			h, _ := newWebTest(t, withVesselStatus(), withObjects(v), withTestDomain())
			h.baseDomain = "poseidon.example"
			h.wakeUser = func(*http.Request) (*auth.User, bool) {
				return &auth.User{ID: testUserID("bob@example.com"), Email: "bob@example.com"}, true
			}
			h.wakeGate = func(context.Context, string, string, string) (bool, error) { return true, nil }

			// HandleProxy must not redirect, proxy, or touch activity.
			rr := httptest.NewRecorder()
			h.HandleProxy(rr, authed(httptest.NewRequest(http.MethodGet, "/sessions/ves-a/", nil), "auth0|bob", "bob@example.com"))
			if rr.Code != tc.wantCode || rr.Header().Get("Location") != "" {
				t.Fatalf("HandleProxy = %d loc=%q, want %d with no redirect", rr.Code, rr.Header().Get("Location"), tc.wantCode)
			}

			// HandleIngressError must not set X-Poseidon-Wake or touch activity.
			req := httptest.NewRequest(http.MethodGet, WakePath, nil)
			req.Host = "ves-a.poseidon.example"
			rr2 := httptest.NewRecorder()
			h.HandleIngressError(rr2, req)
			if rr2.Code != tc.wantCode || rr2.Header().Get("X-Poseidon-Wake") != "" {
				t.Fatalf("HandleIngressError = %d wake=%q, want %d without X-Poseidon-Wake", rr2.Code, rr2.Header().Get("X-Poseidon-Wake"), tc.wantCode)
			}

			// Direct TouchActivity must also no-op.
			h.TouchActivity("ves-a")
			var stored poseidonv1alpha1.Vessel
			if err := h.k8s.Get(ctx, client.ObjectKey{Namespace: "poseidon", Name: "ves-a"}, &stored); err != nil {
				t.Fatal(err)
			}
			if stored.Status.LastActivityTime != nil {
				t.Fatalf("blocked vessel had LastActivityTime stamped: %v", stored.Status.LastActivityTime)
			}
		})
	}
}

func TestHandleProxyReadyVessel(t *testing.T) {
	cases := []struct {
		name     string
		url      string
		wantCode int
	}{
		{name: "redirects to its subdomain", url: "https://ves-a.poseidon.example", wantCode: http.StatusTemporaryRedirect},
		{name: "no subdomain serves a static page", url: "", wantCode: http.StatusNotFound},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			v := &poseidonv1alpha1.Vessel{
				ObjectMeta: metav1.ObjectMeta{Name: "ves-a", Namespace: "poseidon"},
				Spec:       poseidonv1alpha1.VesselSpec{OwnerID: testUserID("bob@example.com"), OwnerEmail: "bob@example.com"},
				Status:     poseidonv1alpha1.VesselStatus{Phase: poseidonv1alpha1.VesselPhaseRunning, PodName: "ves-a", URL: tc.url},
			}
			pod := &corev1.Pod{
				ObjectMeta: metav1.ObjectMeta{Name: "ves-a", Namespace: "poseidon"},
				Status:     corev1.PodStatus{Conditions: []corev1.PodCondition{{Type: corev1.PodReady, Status: corev1.ConditionTrue}}},
			}
			h, _ := newWebTest(t, withVesselStatus(), withObjects(v, pod))
			rr := httptest.NewRecorder()
			h.HandleProxy(rr, authed(httptest.NewRequest(http.MethodGet, "/sessions/ves-a/", nil), "auth0|bob", "bob@example.com"))
			if rr.Code != tc.wantCode {
				t.Fatalf("HandleProxy = %d, want %d", rr.Code, tc.wantCode)
			}
			if strings.Contains(rr.Body.String(), "location.reload") {
				t.Fatal("page reloads itself")
			}
		})
	}
}

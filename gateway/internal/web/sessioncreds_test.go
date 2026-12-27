package web

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"
	"github.com/RapidataAI/poseidon-core/gateway/internal/agents"
	"github.com/RapidataAI/poseidon-core/gateway/internal/agents/agentstest"
	"github.com/RapidataAI/poseidon-core/gateway/internal/usercreds"
	"github.com/RapidataAI/poseidon-core/gateway/internal/vesselhooks"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
	"github.com/RapidataAI/poseidon-core/pkg/openrouterapi"
	"github.com/RapidataAI/poseidon-core/pkg/vesselspec"
)

func newSessionCredsHandler(t *testing.T, vessels ...*poseidonv1alpha1.Vessel) *Handler {
	t.Helper()
	h, _ := newWebTest(t, withVesselStatus(), withVessels(vessels...), withUserCreds())
	return h
}

func credVessel(name string, refs ...poseidonv1alpha1.CredentialRef) *poseidonv1alpha1.Vessel {
	return &poseidonv1alpha1.Vessel{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "poseidon"},
		Spec: poseidonv1alpha1.VesselSpec{
			Harness:        agentstest.Harness,
			OwnerID:        testUserID("alice@example.com"),
			OwnerEmail:     "alice@example.com",
			CredentialRefs: refs,
		},
		Status: poseidonv1alpha1.VesselStatus{Phase: poseidonv1alpha1.VesselPhaseRunning},
	}
}

// A pod that started before a credential switch still runs on the previous person's credential,
// whatever the spec says.
func TestCredentialStale(t *testing.T) {
	started := metav1.NewTime(time.Now().Add(-time.Hour))
	after := started.Add(time.Minute).UTC().Format(time.RFC3339)
	before := started.Add(-time.Minute).UTC().Format(time.RFC3339)

	cases := []struct {
		name    string
		phase   poseidonv1alpha1.VesselPhase
		start   *metav1.Time
		changed string
		want    bool
	}{
		{"changed after pod start", poseidonv1alpha1.VesselPhaseRunning, &started, after, true},
		{"changed before pod start", poseidonv1alpha1.VesselPhaseRunning, &started, before, false},
		{"no change recorded", poseidonv1alpha1.VesselPhaseRunning, &started, "", false},
		{"sleeping has no pod", poseidonv1alpha1.VesselPhaseSleeping, &started, after, false},
		{"no start time", poseidonv1alpha1.VesselPhaseRunning, nil, after, false},
		{"malformed stamp", poseidonv1alpha1.VesselPhaseRunning, &started, "not-a-time", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			v := credVessel("s1")
			v.Status.Phase = tc.phase
			v.Status.StartTime = tc.start
			if tc.changed != "" {
				v.Annotations = map[string]string{vesselspec.CredentialChangedAtAnnotation: tc.changed}
			}
			if got := vesselspec.CredentialStale(v); got != tc.want {
				t.Fatalf("CredentialStale = %v, want %v", got, tc.want)
			}
		})
	}
}

func postCredentials(t *testing.T, h *Handler, name, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := authed(httptest.NewRequest(http.MethodPost,
		fmt.Sprintf("/api/sessions/%s/credentials", name), strings.NewReader(body)),
		"auth0|caller", "caller@example.com")
	rr := httptest.NewRecorder()
	h.sessions.actions.handleSetCredentials(rr, req, name)
	return rr
}

// The switch swaps the previous person's Secret for the caller's beside the shared refs, mounts the module's
// pick and the hooks' keys, stamps the change, clears KeepWarm (else no remount) and restarts the pod.
func TestHandleSetCredentialsSwapsAndMarksChanged(t *testing.T) {
	v := credVessel("s1",
		poseidonv1alpha1.CredentialRef{SecretRef: "poseidon-credentials"},
		poseidonv1alpha1.CredentialRef{SecretRef: usercreds.SecretName(testUserID("alice@example.com"))},
	)
	v.Spec.KeepWarm = true
	resumeAt := metav1.NewTime(time.Now().Add(time.Hour))
	v.Status.Chats = map[string]poseidonv1alpha1.VesselChat{"cht_a": {Session: "chat-a", Limit: "rate_limit", LimitResumeAt: &resumeAt}}
	h := newSessionCredsHandler(t, v)
	agentstest.Give(t, h.userCreds, testUserID("caller@example.com"))
	if err := h.userCreds.Set(context.Background(), testUserID("caller@example.com"),
		openrouterapi.KeyKind, "sk-or-v1-0123456789abcdef0123456789abcdef"); err != nil {
		t.Fatalf("seed openrouter key: %v", err)
	}
	hooks := &vesselhooks.Hooks{Creds: h.userCreds}
	_ = hooks.OnCreate("openrouter", func(c *moduleapi.VesselCreate) { c.Keys = append(c.Keys, "openrouter") })
	h.createHooks = hooks

	rr := postCredentials(t, h, "s1", `{"userId":"`+testUserID("caller@example.com")+`"}`)
	if rr.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 (body=%s)", rr.Code, rr.Body)
	}

	var got poseidonv1alpha1.Vessel
	if err := h.sessions.k8s.Get(context.Background(),
		client.ObjectKey{Namespace: "poseidon", Name: "s1"}, &got); err != nil {
		t.Fatalf("reload vessel: %v", err)
	}
	if want := usercreds.SecretName(testUserID("caller@example.com")); userCredentialSecret(&got) != want {
		t.Fatalf("mounted secret = %q, want %q", userCredentialSecret(&got), want)
	}
	refs := got.Spec.CredentialRefs
	if len(refs) != 2 || refs[0].SecretRef != "poseidon-credentials" {
		t.Fatalf("refs = %+v, want the shared ref then the caller's alone", refs)
	}
	if refs[1].EnvMapping[openrouterapi.KeyEnv] == "" || !paneTokenMounted(refs) {
		t.Fatalf("the switch dropped the module's token or the OpenRouter key a hook asks for: %+v", refs)
	}
	if got.Spec.KeepWarm {
		t.Fatalf("KeepWarm still set; the pod can never sleep to remount")
	}
	if got.Status.Chats["cht_a"].LimitResumeAt != nil || strings.Contains(rr.Body.String(), "limitResumeAt") {
		t.Fatalf("the switched login still continues the limited chat: %s", rr.Body)
	}
	if got.Annotations[vesselspec.CredentialChangedAtAnnotation] == "" {
		t.Fatalf("credential-changed-at annotation not stamped")
	}
	if got.Status.Phase != poseidonv1alpha1.VesselPhaseSleeping || got.Status.LastActivityTime == nil ||
		time.Since(got.Status.LastActivityTime.Time) > time.Minute {
		t.Fatalf("running pod not restarted: phase=%s activity=%v", got.Status.Phase, got.Status.LastActivityTime)
	}
}

// The picker names an entry of the caller's own credential: one the module knows mounts it, one it
// does not is the module's 404, which leaves the mount alone.
func TestHandleSetCredentialsPicksOwnEntry(t *testing.T) {
	alice := usercreds.SecretName(testUserID("alice@example.com"))
	for _, tc := range []struct {
		choice  string
		code    int
		mounted string
	}{
		{agentstest.Choice, http.StatusOK, usercreds.SecretName(testUserID("caller@example.com"))},
		{"gone", http.StatusNotFound, alice},
	} {
		t.Run(tc.choice, func(t *testing.T) {
			h := newSessionCredsHandler(t, credVessel("s1", poseidonv1alpha1.CredentialRef{SecretRef: alice}))
			agentstest.Give(t, h.userCreds, testUserID("caller@example.com"))
			rr := postCredentials(t, h, "s1", fmt.Sprintf(`{"tokenId":%q}`, tc.choice))
			if rr.Code != tc.code {
				t.Fatalf("status = %d, want %d (body=%s)", rr.Code, tc.code, rr.Body)
			}
			if tc.code == http.StatusNotFound && !strings.Contains(rr.Body.String(), "token_not_found") {
				t.Fatalf("body = %s, want the module's token_not_found", rr.Body)
			}
			var got poseidonv1alpha1.Vessel
			if err := h.sessions.k8s.Get(context.Background(), client.ObjectKey{Namespace: "poseidon", Name: "s1"}, &got); err != nil {
				t.Fatalf("reload vessel: %v", err)
			}
			if secret := userCredentialSecret(&got); secret != tc.mounted || (tc.code == http.StatusOK) != paneTokenMounted(got.Spec.CredentialRefs) {
				t.Fatalf("mounted %q, refs %+v; want %q", secret, got.Spec.CredentialRefs, tc.mounted)
			}
		})
	}
}

// A switch onto a caller with no credential is a 428, of an unknown session a 404; each leaves
// the mount alone.
func TestHandleSetCredentialsRefusals(t *testing.T) {
	alice := usercreds.SecretName(testUserID("alice@example.com"))
	for _, tc := range []struct {
		name, session string
		want          int
		module        agents.State
	}{
		{"caller without a credential", "s1", http.StatusPreconditionRequired, agents.Serving},
		{"unknown session", "nope", http.StatusNotFound, agents.Serving},
		{"agent module off", "s1", http.StatusBadRequest, agents.Disabled},
	} {
		t.Run(tc.name, func(t *testing.T) {
			v := credVessel("s1",
				poseidonv1alpha1.CredentialRef{SecretRef: "poseidon-credentials"}, poseidonv1alpha1.CredentialRef{SecretRef: alice})
			h := newSessionCredsHandler(t, v)
			h.agents = paneAgents(t, tc.module, h.userCreds)
			agentstest.Give(t, h.userCreds, testUserID("bob@example.com"))
			if rr := postCredentials(t, h, tc.session, `{}`); rr.Code != tc.want {
				t.Fatalf("status = %d, want %d (body=%s)", rr.Code, tc.want, rr.Body)
			}
			var got poseidonv1alpha1.Vessel
			if err := h.sessions.k8s.Get(context.Background(), client.ObjectKey{Namespace: "poseidon", Name: "s1"}, &got); err != nil {
				t.Fatalf("reload vessel: %v", err)
			}
			if userCredentialSecret(&got) != alice {
				t.Fatalf("refused switch must leave the credential alone, got %+v", got.Spec.CredentialRefs)
			}
		})
	}
}

func TestHandleSharedCredentialsValidatesKindOnGet(t *testing.T) {
	h := newSessionCredsHandler(t)
	for _, tc := range []struct {
		path string
		want int
	}{
		{"/api/shared/credentials", http.StatusOK},
		{"/api/shared/credentials/openrouter", http.StatusOK},
		{"/api/shared/credentials/nonexistent", http.StatusBadRequest},
	} {
		rr := httptest.NewRecorder()
		req := authed(httptest.NewRequest(http.MethodGet, tc.path, nil), "auth0|alice", "alice@example.com")
		h.HandleSharedCredentials(rr, req)
		if rr.Code != tc.want {
			t.Errorf("GET %s = %d, want %d (%s)", tc.path, rr.Code, tc.want, rr.Body.String())
		}
	}
}

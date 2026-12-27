package web

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	kerrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"
	"github.com/RapidataAI/poseidon-core/gateway/internal/agents"
	"github.com/RapidataAI/poseidon-core/gateway/internal/agents/agentstest"
	"github.com/RapidataAI/poseidon-core/gateway/internal/chatstore"
	"github.com/RapidataAI/poseidon-core/gateway/internal/db/dbtest"
	"github.com/RapidataAI/poseidon-core/gateway/internal/usercreds"
	"github.com/RapidataAI/poseidon-core/gateway/internal/vessel"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
	"github.com/RapidataAI/poseidon-core/pkg/openrouterapi"
	"github.com/RapidataAI/poseidon-core/pkg/vesselspec"
)

func ownedVessel(name, ownerName, ownerEmail string) poseidonv1alpha1.Vessel {
	return poseidonv1alpha1.Vessel{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "poseidon"},
		Spec: poseidonv1alpha1.VesselSpec{
			OwnerName:  ownerName,
			OwnerID:    testUserID(ownerEmail),
			OwnerEmail: ownerEmail,
		},
		Status: poseidonv1alpha1.VesselStatus{Phase: poseidonv1alpha1.VesselPhaseRunning},
	}
}

func postReassign(t *testing.T, h *Handler, name, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := authed(httptest.NewRequest(http.MethodPost, "/api/sessions/"+name+"/reassign", strings.NewReader(body)), "auth0|alice", "alice@example.com")
	rr := httptest.NewRecorder()
	h.HandleSessions(rr, req)
	return rr
}

func TestReassignMovesOwner(t *testing.T) {
	h := newTestHandler(t, ownedVessel("session-1", "Alice", "alice@example.com"))

	rr := postReassign(t, h, "session-1", `{"userId":"`+testUserID("bob@example.com")+`"}`)
	if rr.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rr.Code, rr.Body.String())
	}

	var resp sessionResponse
	if err := json.NewDecoder(rr.Body).Decode(&resp); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if resp.OwnerID != testUserID("bob@example.com") || resp.OwnerEmail != "bob@example.com" {
		t.Fatalf("response owner = %q/%q, want bob's", resp.OwnerID, resp.OwnerEmail)
	}

	// The change must be persisted on the Vessel spec, not just echoed back.
	var v poseidonv1alpha1.Vessel
	if err := h.k8s.Get(httptest.NewRequest("", "/", nil).Context(),
		client.ObjectKey{Namespace: "poseidon", Name: "session-1"}, &v); err != nil {
		t.Fatalf("get vessel: %v", err)
	}
	if v.Spec.OwnerID != testUserID("bob@example.com") || v.Spec.OwnerEmail != "bob@example.com" {
		t.Fatalf("persisted owner = %q/%q, want bob's", v.Spec.OwnerID, v.Spec.OwnerEmail)
	}
}

// A missing email, an unknown session and a GET are refused.
func TestReassignRefusals(t *testing.T) {
	h := newTestHandler(t, ownedVessel("session-1", "Alice", "alice@example.com"))
	for _, tc := range []struct {
		method, name, body string
		want               int
	}{
		{http.MethodPost, "session-1", `{"name":"Bob"}`, http.StatusBadRequest},
		{http.MethodPost, "ghost", `{"userId":"` + testUserID("bob@example.com") + `"}`, http.StatusNotFound},
		{http.MethodGet, "session-1", "", http.StatusMethodNotAllowed},
	} {
		rr := httptest.NewRecorder()
		h.HandleSessions(rr, authed(httptest.NewRequest(tc.method, "/api/sessions/"+tc.name+"/reassign", strings.NewReader(tc.body)), "auth0|alice", "alice@example.com"))
		if rr.Code != tc.want {
			t.Errorf("%s %s %s = %d, want %d", tc.method, tc.name, tc.body, rr.Code, tc.want)
		}
	}
}

// TestReassignCarriesChildChatsIntegration: a transfer moves the vessels under the chat, never one a third person owns.
func TestReassignCarriesChildChatsIntegration(t *testing.T) {
	ctx := context.Background()
	database := dbtest.OpenDB(t)
	chats := chatstore.New(database)

	const alice, bob, dave = "rtree-alice@example.com", "rtree-bob@example.com", "rtree-dave@example.com"
	n := func(s string) string { return "rtree-" + s + "-" + strconv.FormatInt(time.Now().UnixNano()%1e9, 36) }
	root, child, grand, daves := n("root"), n("child"), n("grand"), n("daves")
	vessels := []struct{ name, owner, parent string }{
		{root, alice, ""},
		{child, alice, root},
		{grand, alice, child},
		{daves, dave, root},
	}
	var crs []poseidonv1alpha1.Vessel
	ids := map[string]string{}
	uid := map[string]string{}
	for _, u := range []string{alice, bob, dave} {
		id, err := chats.EnsureUser(ctx, u, u)
		if err != nil {
			t.Fatalf("EnsureUser: %v", err)
		}
		uid[u] = id
	}
	for _, v := range vessels {
		crs = append(crs, ownedVessel(v.name, v.owner, v.owner))
		id, err := chats.EnsureChatOnVessel(ctx, uid[alice], chatstore.SourceDashboard, v.name, v.name, v.name)
		if err != nil {
			t.Fatalf("chat %s: %v", v.name, err)
		}
		ids[v.name] = id
		if v.parent != "" {
			if err := chats.SetChatParent(ctx, ids[v.name], ids[v.parent]); err != nil {
				t.Fatalf("SetChatParent: %v", err)
			}
		}
	}
	h := newTestHandler(t, crs...)
	withChatStore(h, chats)

	req := authed(httptest.NewRequest(http.MethodPost, "/api/sessions/"+root+"/reassign", strings.NewReader(`{"userId":"`+testUserID(bob)+`"}`)), "sub", alice)
	rr := httptest.NewRecorder()
	h.HandleSessions(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("reassign = %d: %s", rr.Code, rr.Body.String())
	}
	for name, want := range map[string]string{root: bob, child: bob, grand: bob, daves: dave} {
		var v poseidonv1alpha1.Vessel
		if err := h.k8s.Get(ctx, client.ObjectKey{Namespace: "poseidon", Name: name}, &v); err != nil {
			t.Fatalf("get %s: %v", name, err)
		}
		if v.Spec.OwnerEmail != want {
			t.Errorf("%s owner = %q, want %q", name, v.Spec.OwnerEmail, want)
		}
		rec, _, err := chats.ChatByRouteID(ctx, ids[name])
		if err != nil {
			t.Fatalf("chat %s: %v", name, err)
		}
		if wantAuthor := map[bool]string{true: alice, false: bob}[name == daves]; rec.AuthorEmail != wantAuthor {
			t.Errorf("%s chat author = %q, want %q", name, rec.AuthorEmail, wantAuthor)
		}
	}
}

func TestReassignStripsCredentialsRevokesTokenAndEvicts(t *testing.T) {
	ctx := context.Background()
	started := metav1.NewTime(time.Now().Add(-5 * time.Minute).UTC().Truncate(time.Second))
	aliceSec := usercreds.SecretName(testUserID("alice@example.com"))
	v := &poseidonv1alpha1.Vessel{
		ObjectMeta: metav1.ObjectMeta{Name: "s1", Namespace: "poseidon"},
		Spec: poseidonv1alpha1.VesselSpec{
			OwnerID:        testUserID("alice@example.com"),
			OwnerEmail:     "alice@example.com",
			OwnerName:      "Alice",
			TimeoutMinutes: 30,
			KeepWarm:       true,
			CredentialRefs: []poseidonv1alpha1.CredentialRef{
				{SecretRef: "poseidon-credentials"},
				{SecretRef: aliceSec},
			},
		},
		Status: poseidonv1alpha1.VesselStatus{
			Phase:           poseidonv1alpha1.VesselPhaseRunning,
			StartTime:       &started,
			AuthTokenSecret: "s1-auth",
		},
	}
	authSec := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: "s1-auth", Namespace: "poseidon"},
		Data:       map[string][]byte{"token": []byte("secret-bearer")},
	}
	h, _ := newWebTest(t, withVesselStatus(), withObjects(v, authSec), withUserCreds())
	var invalidated []string
	h.invalidatePodKey = func(name string) { invalidated = append(invalidated, name) }

	rr := postReassign(t, h, "s1", `{"userId":"`+testUserID("bob@example.com")+`"}`)
	if rr.Code != http.StatusOK {
		t.Fatalf("reassign status = %d, want 200: %s", rr.Code, rr.Body.String())
	}

	var got poseidonv1alpha1.Vessel
	if err := h.k8s.Get(ctx, client.ObjectKey{Namespace: "poseidon", Name: "s1"}, &got); err != nil {
		t.Fatalf("get vessel: %v", err)
	}
	if got.Spec.OwnerEmail != "bob@example.com" || got.Spec.KeepWarm {
		t.Fatalf("owner=%q keepWarm=%v", got.Spec.OwnerEmail, got.Spec.KeepWarm)
	}
	if userCredentialSecret(&got) != "" || len(got.Spec.CredentialRefs) != 1 || got.Spec.CredentialRefs[0].SecretRef != "poseidon-credentials" {
		t.Fatalf("CredentialRefs = %+v; want only shared poseidon-credentials", got.Spec.CredentialRefs)
	}
	if !vesselspec.NeedsOwnerCredential(&got) || !vesselspec.CredentialStale(&got) {
		t.Fatalf("annotations = %v; want NeedsOwnerCredential and CredentialStale true", got.Annotations)
	}
	if got.Status.Phase != poseidonv1alpha1.VesselPhaseRunning {
		t.Fatalf("phase = %s; want Running (evict via idle-sleep, not MarkRestart)", got.Status.Phase)
	}
	if got.Status.LastActivityTime == nil || time.Since(got.Status.LastActivityTime.Time) < 34*time.Minute ||
		time.Since(got.Status.LastActivityTime.Time) > 2*time.Hour {
		t.Fatalf("LastActivityTime = %v; want backdated past timeout+5m without triggering 24h retention", got.Status.LastActivityTime)
	}
	if got.Spec.RetainUntil == nil || time.Until(got.Spec.RetainUntil.Time) < 23*time.Hour {
		t.Fatalf("RetainUntil = %v; want >= 24h retention floor protecting backdated vessel", got.Spec.RetainUntil)
	}
	var sec corev1.Secret
	if err := h.k8s.Get(ctx, client.ObjectKey{Namespace: "poseidon", Name: "s1-auth"}, &sec); !kerrors.IsNotFound(err) {
		t.Fatalf("old auth token secret err = %v; want NotFound", err)
	}
	if len(invalidated) != 1 || invalidated[0] != "s1" {
		t.Fatalf("invalidated pod keys = %v; want [s1]", invalidated)
	}
}

func TestReassignRejectsBusyVessel(t *testing.T) {
	ctx := context.Background()
	now := metav1.Now()
	cases := []struct {
		name string
		st   poseidonv1alpha1.VesselStatus
	}{
		{"busy turn", poseidonv1alpha1.VesselStatus{Phase: poseidonv1alpha1.VesselPhaseRunning,
			Chats: map[string]poseidonv1alpha1.VesselChat{"cht_own": {Activity: poseidonv1alpha1.VesselActivityBusy}}}},
		{"run in flight", poseidonv1alpha1.VesselStatus{Phase: poseidonv1alpha1.VesselPhaseRunning, RunHeartbeat: &now}},
		{"pending prompt", poseidonv1alpha1.VesselStatus{Phase: poseidonv1alpha1.VesselPhaseRunning, PendingPrompts: []poseidonv1alpha1.QueuedPrompt{{ID: "p1"}}}},
		{"pending run", poseidonv1alpha1.VesselStatus{Phase: poseidonv1alpha1.VesselPhaseRunning, PendingRuns: []poseidonv1alpha1.QueuedRun{{RunID: 1}}}},
		{"sleeping with pending wake", poseidonv1alpha1.VesselStatus{Phase: poseidonv1alpha1.VesselPhaseSleeping, LastActivityTime: &now}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			aliceSec := usercreds.SecretName(testUserID("alice@example.com"))
			v := &poseidonv1alpha1.Vessel{
				ObjectMeta: metav1.ObjectMeta{Name: "s1", Namespace: "poseidon"},
				Spec: poseidonv1alpha1.VesselSpec{
					OwnerID:        testUserID("alice@example.com"),
					OwnerEmail:     "alice@example.com",
					CredentialRefs: []poseidonv1alpha1.CredentialRef{{SecretRef: aliceSec}},
				},
				Status: tc.st,
			}
			v.Status.AuthTokenSecret = "s1-auth"
			authSec := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "s1-auth", Namespace: "poseidon"}}
			h, _ := newWebTest(t, withVesselStatus(), withObjects(v, authSec), withUserCreds())

			rr := postReassign(t, h, "s1", `{"userId":"`+testUserID("bob@example.com")+`"}`)
			if rr.Code != http.StatusConflict {
				t.Fatalf("status = %d, want 409: %s", rr.Code, rr.Body.String())
			}
			var got poseidonv1alpha1.Vessel
			if err := h.k8s.Get(ctx, client.ObjectKey{Namespace: "poseidon", Name: "s1"}, &got); err != nil {
				t.Fatal(err)
			}
			if got.Spec.OwnerEmail != "alice@example.com" || userCredentialSecret(&got) != aliceSec {
				t.Fatalf("busy refusal mutated vessel: owner=%q secret=%q", got.Spec.OwnerEmail, userCredentialSecret(&got))
			}
			var sec corev1.Secret
			if err := h.k8s.Get(ctx, client.ObjectKey{Namespace: "poseidon", Name: "s1-auth"}, &sec); err != nil {
				t.Fatalf("busy refusal deleted auth token secret: %v", err)
			}
		})
	}
}

func TestReassignOwnerClaimOnWakePromptAndAgentKey(t *testing.T) {
	ctx := context.Background()
	v := &poseidonv1alpha1.Vessel{
		ObjectMeta: metav1.ObjectMeta{
			Name:        "s1",
			Namespace:   "poseidon",
			Annotations: map[string]string{vesselspec.NeedsOwnerCredentialAnnotation: "true"},
		},
		Spec: poseidonv1alpha1.VesselSpec{
			Harness:        agentstest.Harness,
			OwnerID:        testUserID("bob@example.com"),
			OwnerEmail:     "bob@example.com",
			CredentialRefs: []poseidonv1alpha1.CredentialRef{{SecretRef: "poseidon-credentials"}},
		},
		Status: poseidonv1alpha1.VesselStatus{Phase: poseidonv1alpha1.VesselPhaseSleeping},
	}
	h, _ := newWebTest(t, withVesselStatus(), withObjects(v), withUserCreds())
	router := &vessel.Router{K8s: h.k8s, Namespace: "poseidon"}
	h.router = router

	// A non-owner admin is refused on wake, prompt, credentials, and warm-pin extend.
	for _, tc := range []struct{ path, body string }{
		{"/api/sessions/s1/wake", ""},
		{"/api/sessions/s1/prompt", `{"prompt":"hi"}`},
		{"/api/sessions/s1/credentials", `{"email":"` + harnessAdmin + `"}`},
		{"/api/sessions/s1/sleep-settings", `{"extendHours":2}`},
		{"/api/sessions/s1/sleep-settings", `{"idleTimeoutMinutes":1440}`},
	} {
		req := signedRequest(http.MethodPost, tc.path, strings.NewReader(tc.body))
		rr := httptest.NewRecorder()
		h.HandleSessions(rr, req)
		if rr.Code != http.StatusConflict {
			t.Errorf("non-owner POST %s = %d (%s), want 409", tc.path, rr.Code, rr.Body.String())
		}
	}

	// New owner (Bob) without registered credentials gets 428 and leaves the vessel asleep.
	req := authed(httptest.NewRequest(http.MethodPost, "/api/sessions/s1/wake", nil), "auth0|bob", "bob@example.com")
	rr := httptest.NewRecorder()
	h.HandleSessions(rr, req)
	if rr.Code != http.StatusPreconditionRequired {
		t.Fatalf("bob without creds wake = %d (%s), want 428", rr.Code, rr.Body.String())
	}

	// Once Bob holds the agent module's credential he wakes and claims the vessel.
	agentstest.Give(t, h.userCreds, testUserID("bob@example.com"))
	req = authed(httptest.NewRequest(http.MethodPost, "/api/sessions/s1/wake", nil), "auth0|bob", "bob@example.com")
	rr = httptest.NewRecorder()
	h.HandleSessions(rr, req)
	if rr.Code != http.StatusAccepted {
		t.Fatalf("bob wake = %d (%s), want 202", rr.Code, rr.Body.String())
	}
	var got poseidonv1alpha1.Vessel
	if err := h.k8s.Get(ctx, client.ObjectKey{Namespace: "poseidon", Name: "s1"}, &got); err != nil {
		t.Fatal(err)
	}
	if vesselspec.NeedsOwnerCredential(&got) || userCredentialSecret(&got) != usercreds.SecretName(testUserID("bob@example.com")) ||
		!paneTokenMounted(got.Spec.CredentialRefs) {
		t.Fatalf("after claim: annotations=%v refs=%+v", got.Annotations, got.Spec.CredentialRefs)
	}
	if got.Status.LastActivityTime == nil {
		t.Fatalf("after claim: LastActivityTime not stamped")
	}

	// An agent-key vessel (an OpenRouter one) mounts the new owner's key on claim.
	reg := agents.New()
	if err := reg.Declare("openrouter", moduleapi.AgentIDs{
		Providers: []string{"openrouter"},
		Harnesses: []string{routerHarness},
	}, func() agents.State { return agents.Serving }); err != nil {
		t.Fatal(err)
	}
	if err := reg.AddKeys("openrouter", func(moduleapi.AgentSelection, moduleapi.SpawnVia) []moduleapi.AgentKey {
		return []moduleapi.AgentKey{{Kind: openrouterapi.KeyKind, Label: "OpenRouter"}}
	}); err != nil {
		t.Fatal(err)
	}
	reg.Seal()
	v2 := &poseidonv1alpha1.Vessel{
		ObjectMeta: metav1.ObjectMeta{
			Name:        "s2",
			Namespace:   "poseidon",
			Annotations: map[string]string{vesselspec.NeedsOwnerCredentialAnnotation: "true"},
		},
		Spec: poseidonv1alpha1.VesselSpec{
			Provider:       poseidonv1alpha1.VesselProvider("openrouter"),
			Harness:        routerHarness,
			OwnerID:        testUserID("bob@example.com"),
			OwnerEmail:     "bob@example.com",
			CredentialRefs: []poseidonv1alpha1.CredentialRef{{SecretRef: "poseidon-credentials"}},
		},
		Status: poseidonv1alpha1.VesselStatus{Phase: poseidonv1alpha1.VesselPhaseSleeping},
	}
	h2, _ := newWebTest(t, withVesselStatus(), withObjects(v2), withUserCreds())
	h2.agents = reg
	h2.router = &vessel.Router{K8s: h2.k8s, Namespace: "poseidon"}

	req2 := authed(httptest.NewRequest(http.MethodPost, "/api/sessions/s2/wake", nil), "auth0|bob", "bob@example.com")
	rr2 := httptest.NewRecorder()
	h2.HandleSessions(rr2, req2)
	if rr2.Code != http.StatusPreconditionRequired {
		t.Fatalf("agent-key wake without key = %d (%s), want 428", rr2.Code, rr2.Body.String())
	}
	if err := h2.userCreds.Set(ctx, testUserID("bob@example.com"), openrouterapi.KeyKind, "sk-or-v1-0123456789abcdef0123456789abcdef"); err != nil {
		t.Fatal(err)
	}
	req2 = authed(httptest.NewRequest(http.MethodPost, "/api/sessions/s2/wake", nil), "auth0|bob", "bob@example.com")
	rr2 = httptest.NewRecorder()
	h2.HandleSessions(rr2, req2)
	if rr2.Code != http.StatusAccepted {
		t.Fatalf("agent-key wake with key = %d (%s), want 202", rr2.Code, rr2.Body.String())
	}
	var got2 poseidonv1alpha1.Vessel
	if err := h2.k8s.Get(ctx, client.ObjectKey{Namespace: "poseidon", Name: "s2"}, &got2); err != nil {
		t.Fatal(err)
	}
	if vesselspec.NeedsOwnerCredential(&got2) || userCredentialSecret(&got2) != usercreds.SecretName(testUserID("bob@example.com")) {
		t.Fatalf("agent-key claim: annotations=%v refs=%+v", got2.Annotations, got2.Spec.CredentialRefs)
	}

	// A harness that mounts nothing from its owner still requires the owner claim.
	plainReg := agents.New()
	if err := plainReg.Declare("plain", moduleapi.AgentIDs{Harnesses: []string{"plain-cli"}}, func() agents.State { return agents.Serving }); err != nil {
		t.Fatal(err)
	}
	plainReg.Seal()
	v3 := &poseidonv1alpha1.Vessel{
		ObjectMeta: metav1.ObjectMeta{Name: "s3", Namespace: "poseidon"},
		Spec: poseidonv1alpha1.VesselSpec{
			Harness:        "plain-cli",
			OwnerID:        testUserID("alice@example.com"),
			OwnerEmail:     "alice@example.com",
			CredentialRefs: []poseidonv1alpha1.CredentialRef{{SecretRef: "poseidon-credentials"}},
		},
		Status: poseidonv1alpha1.VesselStatus{Phase: poseidonv1alpha1.VesselPhaseSleeping},
	}
	h3, _ := newWebTest(t, withVesselStatus(), withObjects(v3), withUserCreds())
	h3.agents = plainReg
	h3.router = &vessel.Router{K8s: h3.k8s, Namespace: "poseidon"}

	if rr := postReassign(t, h3, "s3", `{"userId":"`+testUserID("bob@example.com")+`"}`); rr.Code != http.StatusOK {
		t.Fatalf("plain reassign = %d: %s", rr.Code, rr.Body.String())
	}
	var got3 poseidonv1alpha1.Vessel
	if err := h3.k8s.Get(ctx, client.ObjectKey{Namespace: "poseidon", Name: "s3"}, &got3); err != nil {
		t.Fatal(err)
	}
	if !vesselspec.NeedsOwnerCredential(&got3) {
		t.Fatalf("plain reassign must set NeedsOwnerCredentialAnnotation, got %v", got3.Annotations)
	}
	rrAdmin := httptest.NewRecorder()
	h3.HandleSessions(rrAdmin, signedRequest(http.MethodPost, "/api/sessions/s3/wake", nil))
	if rrAdmin.Code != http.StatusConflict {
		t.Fatalf("non-owner wake on reassigned plain-cli vessel = %d, want 409", rrAdmin.Code)
	}
	rrBob := httptest.NewRecorder()
	h3.HandleSessions(rrBob, authed(httptest.NewRequest(http.MethodPost, "/api/sessions/s3/wake", nil), "auth0|bob", "bob@example.com"))
	if rrBob.Code != http.StatusAccepted {
		t.Fatalf("new owner wake on reassigned plain-cli vessel = %d (%s), want 202", rrBob.Code, rrBob.Body.String())
	}

}

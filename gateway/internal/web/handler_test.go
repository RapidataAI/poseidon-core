package web

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"
	"github.com/RapidataAI/poseidon-core/gateway/internal/agents/agentstest"
	"github.com/RapidataAI/poseidon-core/gateway/internal/auth"
	"github.com/RapidataAI/poseidon-core/pkg/chatsession"
	"github.com/RapidataAI/poseidon-core/pkg/ids"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
	"github.com/RapidataAI/poseidon-core/pkg/openrouterapi"
	"github.com/RapidataAI/poseidon-core/pkg/vesselspec"
)

// The handler paginates in memory after a single LIST, so pagination runs end to end
// on the fake client despite its lack of Limit/Continue support.

func newTestHandler(t *testing.T, vessels ...poseidonv1alpha1.Vessel) *Handler {
	t.Helper()
	objs := make([]client.Object, 0, len(vessels))
	for i := range vessels {
		v := vessels[i]
		objs = append(objs, &v)
	}
	h, _ := newWebTest(t, withObjects(objs...), withTestDomain(), withRegisteredUsers())
	return h
}

// registeredTestUsers hold the fake agent module's token in every newTestHandler, since no session
// on its harness starts without one.
var registeredTestUsers = map[string]string{
	testUserSub:   testUserEmail,
	"auth0|bob":   "bob@example.com",
	"auth0|alice": "alice@example.com",
}

const (
	testUserSub   = "auth0|test"
	testUserEmail = "test@example.com"
)

// seedVessels returns n vessels with deterministic names and timestamps.
// Index i maps to session-NNNN; higher i means younger (more recent creation
// time), so seedVessels(10)[9] is the newest vessel.
func seedVessels(n int) []poseidonv1alpha1.Vessel {
	out := make([]poseidonv1alpha1.Vessel, n)
	base := time.Now().Add(-time.Hour)
	for i := range n {
		out[i] = mkVessel(
			fmt.Sprintf("session-%04d", i),
			base.Add(time.Duration(i)*time.Second),
		)
	}
	return out
}

// mkVessel builds a minimal interactive Running Vessel with the given name
// and creation time.
func mkVessel(name string, createdAt time.Time) poseidonv1alpha1.Vessel {
	return poseidonv1alpha1.Vessel{
		ObjectMeta: metav1.ObjectMeta{
			Name:              name,
			Namespace:         "poseidon",
			CreationTimestamp: metav1.NewTime(createdAt),
		},
		Spec: poseidonv1alpha1.VesselSpec{},
		Status: poseidonv1alpha1.VesselStatus{
			Phase: poseidonv1alpha1.VesselPhaseRunning,
		},
	}
}

func doListRequest(t *testing.T, h *Handler, query string) (sessionListResponse, int) {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/api/sessions?"+query, nil)
	rr := httptest.NewRecorder()
	h.HandleSessions(rr, req)
	if rr.Code != http.StatusOK {
		return sessionListResponse{}, rr.Code
	}
	var body sessionListResponse
	if err := json.NewDecoder(rr.Body).Decode(&body); err != nil {
		t.Fatalf("decode body: %v", err)
	}
	return body, rr.Code
}

// Phase filters narrow the listed sessions to matching phases.
func TestListSessionsFilters(t *testing.T) {
	vessels := seedVessels(20)
	vessels[0].Status.Phase = poseidonv1alpha1.VesselPhaseFailed
	vessels[1].Status.Phase = poseidonv1alpha1.VesselPhaseFailed

	h := newTestHandler(t, vessels...)

	body, _ := doListRequest(t, h, "phase=Failed")
	if len(body.Items) != 2 {
		t.Fatalf("phase=Failed returned %d items, want 2", len(body.Items))
	}
	for _, it := range body.Items {
		if it.Phase != "Failed" {
			t.Fatalf("item %q has phase %q, want Failed", it.Name, it.Phase)
		}
	}
}

// doCreateRequest posts a JSON body to /api/sessions and returns the parsed
// response body together with the HTTP status. Tests use it both to check the
// happy-path response shape and to assert error structures from validation
// failures without re-implementing the http boilerplate per case.
func doCreateRequest(t *testing.T, h *Handler, body string) (sessionResponse, int, string) {
	t.Helper()
	req := authed(httptest.NewRequest(http.MethodPost, "/api/sessions", strings.NewReader(body)), testUserSub, testUserEmail)
	req.Header.Set("Content-Type", "application/json")
	rr := httptest.NewRecorder()
	h.HandleSessions(rr, req)
	if rr.Code >= 400 {
		return sessionResponse{}, rr.Code, rr.Body.String()
	}
	var resp sessionResponse
	if err := json.NewDecoder(rr.Body).Decode(&resp); err != nil {
		t.Fatalf("decode body: %v", err)
	}
	return resp, rr.Code, ""
}

// Each create field lands on the Vessel spec; no effort leaves the field empty, which
// keeps the pod off the --effort flag entirely.
func TestCreateSessionPersistsSpecFields(t *testing.T) {
	for _, c := range []struct {
		name, body string
		check      func(sessionResponse, poseidonv1alpha1.Vessel) error
	}{
		{"model", `{"prompt":"do the thing","model":"pane-large"}`, func(r sessionResponse, v poseidonv1alpha1.Vessel) error {
			if r.Model != "pane-large" || v.Spec.Model != "pane-large" {
				return fmt.Errorf("model = %q on the response, %q on the spec", r.Model, v.Spec.Model)
			}
			return nil
		}},
		{"effort", `{"prompt":"hi","effort":"xhigh"}`, func(_ sessionResponse, v poseidonv1alpha1.Vessel) error {
			if v.Spec.Effort != poseidonv1alpha1.VesselEffortXHigh {
				return fmt.Errorf("effort = %q, want xhigh", v.Spec.Effort)
			}
			return nil
		}},
		{"defaults", `{"prompt":"hi"}`, func(r sessionResponse, v poseidonv1alpha1.Vessel) error {
			if v.Spec.Effort != "" || r.Mode != sessionModeCli ||
				r.AgentMode != string(poseidonv1alpha1.VesselAgentModeBuild) || v.Spec.AgentMode != poseidonv1alpha1.VesselAgentModeBuild {
				return fmt.Errorf("effort %q, mode %q, agentMode %q on the response and %q on the spec; want none, cli, build",
					v.Spec.Effort, r.Mode, r.AgentMode, v.Spec.AgentMode)
			}
			return nil
		}},
		{"plan agent mode", `{"prompt":"investigate","agentMode":"plan"}`, func(r sessionResponse, v poseidonv1alpha1.Vessel) error {
			if r.AgentMode != string(poseidonv1alpha1.VesselAgentModePlan) || v.Spec.AgentMode != poseidonv1alpha1.VesselAgentModePlan {
				return fmt.Errorf("agentMode = %q on the response, %q on the spec", r.AgentMode, v.Spec.AgentMode)
			}
			return nil
		}},
		{"agent mode normalized", `{"prompt":"hi","agentMode":"  PLAN  "}`, func(r sessionResponse, _ poseidonv1alpha1.Vessel) error {
			if r.AgentMode != "plan" {
				return fmt.Errorf("response agentMode = %q, want plan", r.AgentMode)
			}
			return nil
		}},
		// An org image boots without /opt/poseidon unless the platform image is pinned.
		{"platform image", `{"prompt":"hi","mode":"cli"}`, func(_ sessionResponse, v poseidonv1alpha1.Vessel) error {
			if v.Spec.PlatformImage != "poseidon-platform:test" {
				return fmt.Errorf("platformImage = %q", v.Spec.PlatformImage)
			}
			return nil
		}},
		// A dedicated cli chat carries DashboardChatSpace so the operator runs the reply-stream tailer.
		{"cli mode", `{"prompt":"hi","mode":"cli"}`, func(r sessionResponse, v poseidonv1alpha1.Vessel) error {
			if r.Mode != sessionModeCli || v.Annotations[chatsession.ChatSpaceAnnotation] != chatsession.DashboardChatSpace {
				return fmt.Errorf("mode %q, chat-space %q", r.Mode, v.Annotations[chatsession.ChatSpaceAnnotation])
			}
			return nil
		}},
		// Repo scoping must not knock a session off the transcript-streaming path.
		{"repo keeps the chat-space annotation", `{"prompt":"fix the flaky test","repo":"https://github.com/example-org/dutch-boy.git"}`,
			func(_ sessionResponse, v poseidonv1alpha1.Vessel) error {
				if len(v.Spec.Repos) != 1 || v.Spec.Repos[0].URL != "https://github.com/example-org/dutch-boy.git" {
					return fmt.Errorf("repos = %+v, want the requested clone URL", v.Spec.Repos)
				}
				if got := v.Annotations[chatsession.ChatSpaceAnnotation]; got != chatsession.DashboardChatSpace {
					return fmt.Errorf("chat-space annotation = %q, want %q", got, chatsession.DashboardChatSpace)
				}
				return nil
			}},
	} {
		t.Run(c.name, func(t *testing.T) {
			h := newTestHandler(t)
			h.router.PlatformImage = "poseidon-platform:test"

			resp, code, body := doCreateRequest(t, h, c.body)
			if code != http.StatusCreated {
				t.Fatalf("status = %d, want 201 (body=%s)", code, body)
			}
			var got poseidonv1alpha1.Vessel
			if err := h.k8s.Get(context.Background(),
				client.ObjectKey{Namespace: "poseidon", Name: resp.Name}, &got); err != nil {
				t.Fatalf("get vessel: %v", err)
			}
			if err := c.check(resp, got); err != nil {
				t.Fatal(err)
			}
		})
	}
}

// A bad effort, agent mode or mode is a structured 400 before any Vessel exists: the
// harness only warns on a bad --effort and runs anyway, so a typo would look like it took.
func TestCreateSessionRejectsUnknownValues(t *testing.T) {
	for body, wantCode := range map[string]string{
		`{not json`:                             "bad_request",
		`{"prompt":"hi","effort":"ultra"}`:      "invalid_effort",
		`{"prompt":"hi","agentMode":"explore"}`: "invalid_agent_mode",
	} {
		h := newTestHandler(t)

		_, code, errBody := doCreateRequest(t, h, body)
		if code != http.StatusBadRequest {
			t.Fatalf("%s: status = %d, want 400 (body=%s)", body, code, errBody)
		}
		var jsonErr map[string]string
		if err := json.NewDecoder(strings.NewReader(errBody)).Decode(&jsonErr); err != nil || jsonErr["error"] != wantCode {
			t.Fatalf("%s: body = %q, want error code %s", body, errBody, wantCode)
		}
		var list poseidonv1alpha1.VesselList
		if err := h.k8s.List(context.Background(), &list); err != nil || len(list.Items) != 0 {
			t.Fatalf("%s: vessels = %d (%v), want none", body, len(list.Items), err)
		}
	}
	h := newTestHandler(t)
	if _, code, errBody := doCreateRequest(t, h, ""); code != http.StatusCreated {
		t.Fatalf("empty body: status = %d, want 201 (body=%s)", code, errBody)
	}
}

// An openrouter/ model is only launchable where something in the pod can resolve it: on a native
// provider harness it round-trips verbatim (the operator routes it by prefix), while a harness and a
// provider that run only their own model family are refused with a 400 naming the reason.
func TestCreateSessionOpenRouterModel(t *testing.T) {
	h := newTestHandler(t)
	h.agents = openRouterAgents(t)
	agentstest.Declare(t, h.agents, h.userCreds)
	agentstest.DeclareRelay(t, h.agents)
	if err := h.userCreds.Set(context.Background(), testUserID(testUserEmail),
		openrouterapi.KeyKind, "sk-or-v1-0123456789abcdef0123456789abcdef"); err != nil {
		t.Fatalf("seed openrouter key: %v", err)
	}

	resp, code, _ := doCreateRequest(t, h,
		`{"prompt":"do the thing","model":"openrouter/z-ai/glm-5.3"}`)
	if code != http.StatusCreated {
		t.Fatalf("status = %d, want 201", code)
	}
	var got poseidonv1alpha1.Vessel
	if err := h.k8s.Get(httptest.NewRequest("", "/", nil).Context(),
		client.ObjectKey{Namespace: "poseidon", Name: resp.Name}, &got); err != nil {
		t.Fatalf("get vessel: %v", err)
	}
	if got.Spec.Model != "openrouter/z-ai/glm-5.3" {
		t.Fatalf("vessel.Spec.Model = %q, want openrouter/z-ai/glm-5.3", got.Spec.Model)
	}
	if got.Spec.Provider != moduleapi.NativeProvider {
		t.Fatalf("vessel.Spec.Provider = %q, want the native provider", got.Spec.Provider)
	}

	for name, tc := range map[string]struct{ body, code string }{
		"relay harness":  {`{"prompt":"x","model":"openrouter/z-ai/glm-5.3","harness":"relay"}`, "invalid_model"},
		"relay provider": {`{"prompt":"x","model":"openrouter/z-ai/glm-5.3","provider":"relay"}`, "invalid_harness"},
	} {
		_, code, errBody := doCreateRequest(t, h, tc.body)
		if code != http.StatusBadRequest {
			t.Errorf("%s: status = %d, want 400", name, code)
		}
		if !strings.Contains(errBody, tc.code) {
			t.Errorf("%s: body = %q, want error code %s", name, errBody, tc.code)
		}
	}
}

// newCredsHandler is the test harness for /api/user/credentials. Unlike
// newTestHandler it wires in a real usercreds.Store backed by the same fake client.
func newCredsHandler(t *testing.T) *Handler {
	t.Helper()
	h, _ := newWebTest(t, withTestDomain(), withUserCreds())
	return h
}

// authed returns r with an OIDC user attached to its context so handlers
// that read auth.UserFromContext succeed without going through cookies.
func authed(r *http.Request, sub, email string) *http.Request {
	ctx := auth.WithUser(r.Context(), &auth.User{Sub: sub, ID: testUserID(email), Email: email, Name: "Test User"})
	return r.WithContext(ctx)
}

func doCredsPut(t *testing.T, h *Handler, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := authed(httptest.NewRequest(http.MethodPut, "/api/user/credentials",
		strings.NewReader(body)), "auth0|creds-test", "user@example.com")
	rr := httptest.NewRecorder()
	h.HandleUserCredentials(rr, req)
	return rr
}

// Unknown credential kinds (including moved module kinds like github) are refused.
func TestCredsPutUnknownKindRefused(t *testing.T) {
	h := newCredsHandler(t)
	for _, body := range []string{`{"kind":"github"}`, fmt.Sprintf(`{"kind":"github","token":%q}`, "ghp_"+strings.Repeat("g", 36))} {
		if rr := doCredsPut(t, h, body); rr.Code != http.StatusBadRequest {
			t.Fatalf("%s: status = %d, want 400 (body=%s)", body, rr.Code, rr.Body)
		}
	}
}

// GET adds each running module's overlay keys after core's; a key core serves never registers, and an
// overlay that fails, or a key it did not declare or left nil, adds nothing.
func TestCredsGetOverlays(t *testing.T) {
	read := func(m map[string]any, err error) func(context.Context, moduleapi.Viewer) (map[string]any, error) {
		return func(_ context.Context, v moduleapi.Viewer) (map[string]any, error) {
			if v.UserID != testUserID("user@example.com") {
				return nil, fmt.Errorf("viewer %+v", v)
			}
			return m, err
		}
	}
	for _, tc := range []struct {
		name    string
		overlay moduleapi.CredentialsOverlay
		regErr  bool
		want    string
	}{
		{"keys after core's", moduleapi.CredentialsOverlay{Keys: []string{"githubLogin", "orgEnvs", "example"},
			Read: read(map[string]any{"githubLogin": "octocat", "orgEnvs": []string{"prod"}, "example": nil, "other": 1}, nil)},
			false, `{"githubLogin":"octocat","hasOpenRouter":true,"orgEnvs":["prod"]}`},
		{"a failed overlay adds nothing", moduleapi.CredentialsOverlay{Keys: []string{"x"},
			Read: read(map[string]any{"x": 1}, errors.New("down"))}, false, `{"hasOpenRouter":true}`},
		{"a core key never registers", moduleapi.CredentialsOverlay{Keys: []string{"hasOpenRouter"},
			Read: read(nil, nil)}, true, `{"hasOpenRouter":true}`},
	} {
		h := newCredsHandler(t)
		if err := h.userCreds.Set(context.Background(), testUserID("user@example.com"),
			openrouterapi.KeyKind, "sk-or-v1-"+strings.Repeat("k", 40)); err != nil {
			t.Fatal(err)
		}
		if err := h.CredentialPoints().Register("example", []moduleapi.CredentialsOverlay{tc.overlay}); (err != nil) != tc.regErr {
			t.Fatalf("%s: register = %v", tc.name, err)
		}
		rr := httptest.NewRecorder()
		h.HandleUserCredentials(rr, authed(httptest.NewRequest(http.MethodGet, "/api/user/credentials", nil), "auth0|creds-test", "user@example.com"))
		var body map[string]json.RawMessage
		if err := json.Unmarshal(rr.Body.Bytes(), &body); err != nil {
			t.Fatalf("%s: decode %s: %v", tc.name, rr.Body, err)
		}
		if b, _ := json.Marshal(body); string(b) != tc.want {
			t.Errorf("%s:\n got %s\nwant %s", tc.name, b, tc.want)
		}
	}
}

// stubChatRouter records calls to the chat router — opening an extra chat as its
// own session on a vessel, delivering keyed prompts, and tearing sessions down.
// Every new chat — plain or feature — mints its own dedicated cli vessel.
func TestCreateSessionMintsDedicatedVessel(t *testing.T) {
	h := newTestHandler(t)

	resp, code, body := doCreateRequest(t, h, `{"prompt":"hello","mode":"cli"}`)
	if code != http.StatusCreated {
		t.Fatalf("status = %d, want 201 (body=%s)", code, body)
	}
	if !ids.IsVessel(resp.Name) {
		t.Fatalf("response.Name = %q, want a fresh vessel name", resp.Name)
	}
	// A chat that owns its vessel has no per-chat session key.
	if resp.SessionKey != "" {
		t.Fatalf("response.SessionKey = %q, want empty for a chat that owns its vessel", resp.SessionKey)
	}
	var list poseidonv1alpha1.VesselList
	if err := h.k8s.List(context.Background(), &list, client.InNamespace("poseidon")); err != nil {
		t.Fatalf("list vessels: %v", err)
	}
	var dedicated int
	for _, v := range list.Items {
		if ids.IsVessel(v.Name) {
			dedicated++
			if v.Spec.OwnerID == "" || v.Spec.OwnerID != testUserID(v.Spec.OwnerEmail) {
				t.Fatalf("owner id = %q, want the signed-in person's", v.Spec.OwnerID)
			}
		}
	}
	if dedicated != 1 {
		t.Fatalf("dedicated vessels = %d, want 1", dedicated)
	}
}

// A chat's scheduled limit resume shows only while the vessel can still be continued.
func TestChatStatesShowTheLimitResume(t *testing.T) {
	at := metav1.NewTime(time.Now().Add(time.Hour))
	for _, tc := range []struct {
		name string
		edit func(v *poseidonv1alpha1.Vessel)
		want bool
	}{
		{"a running vessel", func(*poseidonv1alpha1.Vessel) {}, true},
		{"a failed vessel", func(v *poseidonv1alpha1.Vessel) { v.Status.Phase = poseidonv1alpha1.VesselPhaseFailed }, false},
		{"a reassigned vessel", func(v *poseidonv1alpha1.Vessel) {
			v.Annotations = map[string]string{vesselspec.NeedsOwnerCredentialAnnotation: "true"}
		}, false},
	} {
		v := &poseidonv1alpha1.Vessel{Status: poseidonv1alpha1.VesselStatus{Phase: poseidonv1alpha1.VesselPhaseRunning,
			Chats: map[string]poseidonv1alpha1.VesselChat{"cht_a": {Limit: "rate_limit", LimitResumeAt: &at}}}}
		tc.edit(v)
		if got := chatStates(v)["cht_a"].LimitResumeAt != nil; got != tc.want {
			t.Errorf("%s: limitResumeAt shown = %v, want %v", tc.name, got, tc.want)
		}
	}
}

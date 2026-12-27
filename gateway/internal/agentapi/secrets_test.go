package agentapi

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"
	"github.com/RapidataAI/poseidon-core/gateway/internal/chatstore"
	"github.com/RapidataAI/poseidon-core/gateway/internal/secrets"
	"github.com/RapidataAI/poseidon-core/pkg/chatsession"
	"github.com/RapidataAI/poseidon-core/pkg/k8stest"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
	"github.com/RapidataAI/poseidon-core/pkg/sharedpolicy"
	"github.com/RapidataAI/poseidon-core/pkg/vesselspec"
)

type secretsDir struct{ admins map[string]bool }

func (d secretsDir) Can(_ context.Context, e string, _ moduleapi.Permission) bool { return d.admins[e] }

func TestSecretsHandler(t *testing.T) {
	const owner, forker = "owner@example.com", "forker@example.com"
	store := secrets.NewStore(k8stest.NewClient(), "poseidon",
		secretsDir{admins: map[string]bool{owner: true}})
	chats := &fakeChatAuthors{authors: map[string]string{chatstore.SourceDashboard + "|chat-fork": forker}}
	h := &SecretsHandler{Store: store, Chats: chats}
	v := vesForked("ves-secrets", "secret", "chat-fork")
	v.Spec.OwnerID, v.Spec.OwnerEmail = owner, owner
	v.Annotations[chatRouterAnnotationSpace] = chatsession.DashboardChatSpace

	header := ""
	pol := sharedpolicy.Private()
	call := func(method, path, body string) (int, map[string]any) {
		if ok, why := checkSharedRoute(pol, method, path); !ok {
			return http.StatusForbidden, map[string]any{"error": why}
		}
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set(SessionHeader, header)
		ctx := WithSharedPolicy(context.WithValue(req.Context(), vesselContextKey{}, v), pol)
		req = req.WithContext(ctx)
		w := httptest.NewRecorder()
		h.Handle(w, req)
		var out map[string]any
		_ = json.Unmarshal(w.Body.Bytes(), &out)
		return w.Code, out
	}

	chats.authors[chatstore.SourceDashboard+"|chat-fork"] = owner
	if c, out := call(http.MethodPut, "/agent/secrets/user/MONGO_URL", `{"value":"mongodb://owner-host/db"}`); c != http.StatusOK ||
		out["actingAs"] != owner || out["inEnv"] != true || out["hint"] != "••••t/db" {
		t.Fatalf("owner put = %d %v", c, out)
	}
	if c, out := call(http.MethodPut, "/agent/secrets/org/METRICS_API_KEY", `{"value":"metrics-key-a91c"}`); c != http.StatusOK || out["inEnv"] != true {
		t.Fatalf("admin org put = %d %v", c, out)
	}
	// GET /agent/secrets filters personal secrets when shared without personal-secrets, keeps org secrets.
	pol = sharedpolicy.ForTestShared()
	if c, out := call(http.MethodGet, "/agent/secrets", ""); c != http.StatusOK {
		t.Fatalf("shared GET /agent/secrets = %d %v", c, out)
	} else if env, _ := out["env"].(map[string]any); env["METRICS_API_KEY"] == "" || env["MONGO_URL"] != nil {
		t.Fatalf("shared GET without personal-secrets = %v, want only org secret", env)
	}
	pol = sharedpolicy.ForTestShared(sharedpolicy.CapPersonalSecrets)
	if c, out := call(http.MethodGet, "/agent/secrets", ""); c != http.StatusOK {
		t.Fatalf("shared GET with personal-secrets = %d %v", c, out)
	} else if env, _ := out["env"].(map[string]any); env["MONGO_URL"] == nil {
		t.Fatalf("shared GET with personal-secrets = %v, want user secret", env)
	}
	chats.authors[chatstore.SourceDashboard+"|chat-fork"] = forker
	chats.authors[chatstore.SourceDashboard+"|ves-secrets"] = owner
	for _, tc := range []struct {
		name string
		path string
		body string
		pol  *sharedpolicy.Policy
		want int
	}{
		{"user put from the owner's chat, private", "user/MONGO_URL",
			`{"value":"mongodb://owner-host/db","sessionKey":"ves-secrets"}`, sharedpolicy.Private(), http.StatusOK},
		{"user put on shared vessel refused even with personal-secrets", "user/MONGO_URL", `{"value":"v"}`,
			sharedpolicy.ForTestShared(sharedpolicy.CapPersonalSecrets), http.StatusForbidden},
		{"user put from the owner's chat on a shared vessel", "user/MONGO_URL",
			`{"value":"v","sessionKey":"ves-secrets"}`, sharedpolicy.ForTestShared(), http.StatusForbidden},
		{"org put on a shared vessel", "org/METRICS_API_KEY", `{"value":"v"}`, sharedpolicy.ForTestShared(), http.StatusForbidden},
		{"user put from another's chat", "user/MONGO_URL",
			`{"value":"mongodb://forker","sessionKey":"chat-fork"}`, sharedpolicy.Private(), http.StatusForbidden},
	} {
		pol = tc.pol
		if c, _ := call(http.MethodPut, "/agent/secrets/"+tc.path, tc.body); c != tc.want {
			t.Errorf("%s = %d, want %d", tc.name, c, tc.want)
		}
	}
	pol = sharedpolicy.Private()
	header = "chat-fork"
	if c, _ := call(http.MethodPut, "/agent/secrets/user/MONGO_URL", `{"value":"v"}`); c != http.StatusForbidden {
		t.Errorf("put from another's chat named only in the header = %d, want 403", c)
	}
	if c, _ := call(http.MethodPut, "/agent/secrets/user/MONGO_URL", `{"value":"v","sessionKey":"ves-secrets"}`); c != http.StatusBadRequest {
		t.Errorf("body and header naming different sessions = %d, want 400", c)
	}
	header = ""
	if c, _ := call(http.MethodPut, "/agent/secrets/user/MONGO_URL", `{"value":"v","sessionKey":"chat-forged"}`); c != http.StatusBadRequest {
		t.Errorf("put with an unregistered session key = %d, want 400", c)
	}
	if c, _ := call(http.MethodPut, "/agent/secrets/org/X", `{"value":"v","sessionKey":"chat-fork"}`); c != http.StatusForbidden {
		t.Errorf("non-admin org write = %d, want 403", c)
	}
	chats.authors[chatstore.SourceDashboard+"|chat-fork"] = owner
	if c, _ := call(http.MethodPut, "/agent/secrets/team/growth/X", `{"value":"v"}`); c != http.StatusBadRequest {
		t.Errorf("team layer write = %d, want 400", c)
	}
	if c, _ := call(http.MethodPut, "/agent/secrets/user/POSEIDON_AUTH_TOKEN", `{"value":"v"}`); c != http.StatusBadRequest {
		t.Errorf("reserved name = %d, want 400", c)
	}
	for _, tc := range []struct {
		method, path, body string
	}{
		{http.MethodPut, "/agent/secrets/run/user/MONGO_URL", `{"value":"v"}`},
		{http.MethodPut, "/agent/secrets/run/org/MONGO_URL", `{"value":"v"}`},
		{http.MethodDelete, "/agent/secrets/run/user/MONGO_URL", ""},
	} {
		if c, _ := call(tc.method, tc.path, tc.body); c != http.StatusForbidden {
			t.Errorf("%s %s = %d, want 403", tc.method, tc.path, c)
		}
	}

	c, out := call(http.MethodGet, "/agent/secrets", "")
	env, _ := out["env"].(map[string]any)
	if c != http.StatusOK || env["MONGO_URL"] != "mongodb://owner-host/db" || env["METRICS_API_KEY"] != "metrics-key-a91c" {
		t.Fatalf("get = %d %v", c, out)
	}
	if c, out := call(http.MethodDelete, "/agent/secrets/user/MONGO_URL", ""); c != http.StatusOK || out["inEnv"] != true {
		t.Fatalf("delete = %d %v", c, out)
	}
	if _, out := call(http.MethodGet, "/agent/secrets", ""); out["env"].(map[string]any)["MONGO_URL"] != nil {
		t.Errorf("deleted secret still served: %v", out)
	}

	v.Spec.Profile = "research-readonly"
	v.Spec.Snapshot = &poseidonv1alpha1.Snapshot{Profile: &poseidonv1alpha1.SnapshotProfile{Secrets: []string{"NOT_SET"}}}
	if _, out := call(http.MethodGet, "/agent/secrets", ""); len(out["env"].(map[string]any)) != 0 {
		t.Errorf("a profiled vessel got secrets its profile does not name: %v", out)
	}
	v.Spec.Snapshot.Profile.Secrets = []string{"METRICS_API_KEY"}
	if _, out := call(http.MethodGet, "/agent/secrets", ""); len(out["env"].(map[string]any)) != 1 {
		t.Errorf("profiled env = %v, want METRICS_API_KEY only", out)
	}
}

type fakeVCSTokenSource struct {
	info moduleapi.VCSProviderInfo
	env  moduleapi.VCSWorkloadEnv
	err  error
}

func (f fakeVCSTokenSource) Info() moduleapi.VCSProviderInfo {
	if f.info.ID != "" || f.info.Host != "" {
		return f.info
	}
	return moduleapi.VCSProviderInfo{ID: f.env.Provider, Host: f.env.Host}
}

func (f fakeVCSTokenSource) WorkloadEnv(context.Context, string, string, bool) (moduleapi.VCSWorkloadEnv, error) {
	return f.env, f.err
}

func TestSecretsHandlerVCS(t *testing.T) {
	exp := time.Date(2026, 11, 19, 12, 0, 0, 0, time.UTC).Format(time.RFC3339)
	ghOK := fakeVCSTokenSource{env: moduleapi.VCSWorkloadEnv{
		Provider:  "github",
		Host:      "github.com",
		Username:  "x-access-token",
		Primary:   "ghs_a",
		Tokens:    map[string]string{"example-org": "ghs_a", "octocat": "ghs_b"},
		ExpiresAt: exp,
		Author:    &moduleapi.VCSCommitAuthor{Name: "poseidon[bot]", Email: "9+poseidon[bot]@users.noreply.github.com"},
	}}
	ghFail := fakeVCSTokenSource{
		env: moduleapi.VCSWorkloadEnv{Provider: "github", Host: "github.com", Error: "GitHub isn't connected for o@example.com"},
		err: errors.New("no installation"),
	}
	cases := []struct {
		name    string
		sources []moduleapi.WorkloadTokenSource
		profile []string
		golden  string
	}{
		{"no vcs, store off", nil, nil, "no-app.golden"},
		{"minted", []moduleapi.WorkloadTokenSource{ghOK}, nil, "minted.golden"},
		{"mint failed", []moduleapi.WorkloadTokenSource{ghFail}, nil, "mint-failed.golden"},
		{"mint timed out", []moduleapi.WorkloadTokenSource{fakeVCSTokenSource{
			info: moduleapi.VCSProviderInfo{ID: "github", Host: "github.com"},
			err:  context.DeadlineExceeded,
		}}, nil, "mint-timed-out.golden"},
		{"profile without vcs or GITHUB_TOKEN", []moduleapi.WorkloadTokenSource{ghOK}, []string{"X"}, "profile-without-token.golden"},
		{"profile with GITHUB_TOKEN", []moduleapi.WorkloadTokenSource{ghOK}, []string{"GITHUB_TOKEN"}, "minted.golden"},
		{"profile with vcs", []moduleapi.WorkloadTokenSource{ghOK}, []string{"vcs"}, "minted.golden"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var vcsFn func() []moduleapi.WorkloadTokenSource
			if tc.sources != nil {
				vcsFn = func() []moduleapi.WorkloadTokenSource { return tc.sources }
			}
			h := &SecretsHandler{Store: secrets.NewStore(nil, "poseidon", nil), VCS: vcsFn}
			v := &poseidonv1alpha1.Vessel{ObjectMeta: metav1.ObjectMeta{Name: "ves-gh"}}
			v.Spec.OwnerID, v.Spec.OwnerEmail = "o@example.com", "o@example.com"
			if tc.profile != nil {
				v.Spec.Profile = "p"
				v.Spec.Snapshot = &poseidonv1alpha1.Snapshot{Profile: &poseidonv1alpha1.SnapshotProfile{Secrets: tc.profile}}
			}
			req := httptest.NewRequest(http.MethodGet, "/agent/secrets", nil)
			req = req.WithContext(context.WithValue(req.Context(), vesselContextKey{}, v))
			w := httptest.NewRecorder()
			h.Handle(w, req)
			assertGolden(t, w, filepath.Join("secrets", tc.golden))
		})
	}
}

func TestSecretsHandlerNonGitHubVCSOmitsLegacyGitHubKey(t *testing.T) {
	gl := fakeVCSTokenSource{env: moduleapi.VCSWorkloadEnv{
		Provider: "gitlab",
		Host:     "gitlab.example.com",
		Username: "oauth2",
		Primary:  "glpat_123",
	}}
	h := &SecretsHandler{
		Store: secrets.NewStore(nil, "poseidon", nil),
		VCS:   func() []moduleapi.WorkloadTokenSource { return []moduleapi.WorkloadTokenSource{gl} },
	}
	v := &poseidonv1alpha1.Vessel{ObjectMeta: metav1.ObjectMeta{Name: "ves-gl"}}
	v.Spec.OwnerID, v.Spec.OwnerEmail = "o@example.com", "o@example.com"
	req := httptest.NewRequest(http.MethodGet, "/agent/secrets", nil)
	req = req.WithContext(context.WithValue(req.Context(), vesselContextKey{}, v))
	w := httptest.NewRecorder()
	h.Handle(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d (%s)", w.Code, w.Body.String())
	}
	var out map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if _, hasGH := out["github"]; hasGH {
		t.Fatalf("non-github provider must not populate legacy github key: %v", out)
	}
	if vcsList, _ := out["vcs"].([]any); len(vcsList) != 1 {
		t.Fatalf("vcs = %v, want 1 entry", out["vcs"])
	}
}

func TestSecretsHandlerBlocksEnvWhenNeedsOwnerCredential(t *testing.T) {
	h := &SecretsHandler{
		Store: secrets.NewStore(k8stest.NewClient(), "poseidon", nil),
		VCS: func() []moduleapi.WorkloadTokenSource {
			return []moduleapi.WorkloadTokenSource{fakeVCSTokenSource{env: moduleapi.VCSWorkloadEnv{Provider: "github", Primary: "ghs_new_owner"}}}
		},
	}
	v := &poseidonv1alpha1.Vessel{
		ObjectMeta: metav1.ObjectMeta{
			Name:        "ves-reassigned",
			Annotations: map[string]string{vesselspec.NeedsOwnerCredentialAnnotation: "true"},
		},
		Spec: poseidonv1alpha1.VesselSpec{OwnerID: "bob@example.com", OwnerEmail: "bob@example.com"},
	}
	req := httptest.NewRequest(http.MethodGet, "/agent/secrets", nil)
	req = req.WithContext(context.WithValue(req.Context(), vesselContextKey{}, v))
	w := httptest.NewRecorder()
	h.Handle(w, req)
	if w.Code != http.StatusForbidden {
		t.Fatalf("GET /agent/secrets on needs-owner vessel = %d (%s), want 403", w.Code, w.Body.String())
	}
}

func TestSecretsHandlerDropsDuplicateNormalizedVCSHost(t *testing.T) {
	first := fakeVCSTokenSource{env: moduleapi.VCSWorkloadEnv{
		Provider: "gitlab",
		Host:     "gitlab.example.com",
		Primary:  "glpat_first",
	}}
	second := fakeVCSTokenSource{env: moduleapi.VCSWorkloadEnv{
		Provider: "gitlab-shadow",
		Host:     "https://GITLAB.EXAMPLE.COM/",
		Primary:  "glpat_shadow",
	}}
	h := &SecretsHandler{
		Store: secrets.NewStore(nil, "poseidon", nil),
		VCS:   func() []moduleapi.WorkloadTokenSource { return []moduleapi.WorkloadTokenSource{first, second} },
	}
	v := &poseidonv1alpha1.Vessel{ObjectMeta: metav1.ObjectMeta{Name: "ves-dup"}}
	v.Spec.OwnerID, v.Spec.OwnerEmail = "o@example.com", "o@example.com"
	req := httptest.NewRequest(http.MethodGet, "/agent/secrets", nil)
	req = req.WithContext(context.WithValue(req.Context(), vesselContextKey{}, v))
	w := httptest.NewRecorder()
	h.Handle(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d (%s)", w.Code, w.Body.String())
	}
	var out struct {
		VCS []moduleapi.VCSWorkloadEnv `json:"vcs"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if len(out.VCS) != 1 || out.VCS[0].Primary != "glpat_first" {
		t.Fatalf("vcs = %+v, want only first source", out.VCS)
	}
}

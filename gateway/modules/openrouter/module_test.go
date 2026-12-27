package openrouter

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"
	"github.com/RapidataAI/poseidon-core/pkg/harness/harnesstest"
	"github.com/RapidataAI/poseidon-core/pkg/k8stest"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi/moduletest"
	"github.com/RapidataAI/poseidon-core/pkg/openrouterapi"
)

// A vessel on the OpenCode harness or an openrouter/ model mounts the OpenRouter key, and a missing
// one is refused in the words each surface always used.
func TestKeysWordTheRefusalPerSurface(t *testing.T) {
	if a := New().Manifest().Agents; len(a.Providers) != 0 || !slices.Equal(a.Harnesses, []string{"opencode"}) ||
		!slices.Equal(a.ModelPrefixes, []string{"openrouter/"}) {
		t.Fatalf("agents = %+v, want the opencode harness and openrouter/ models (they are written onto Vessel CRs)", a)
	}
	host := moduletest.New(t, New())
	if keys := host.AgentKeys(moduleapi.AgentSelection{Model: "claude-opus-5"}, moduleapi.ViaDashboard); len(keys) != 0 {
		t.Errorf("a Claude vessel mounts %v", keys)
	}
	if keys := host.AgentKeys(moduleapi.AgentSelection{Harness: "opencode"}, moduleapi.ViaSpawner); len(keys) != 1 {
		t.Errorf("an opencode vessel mounts %v, want the OpenRouter key", keys)
	}
	want := map[moduleapi.SpawnVia]struct {
		status int
		msg    string
	}{
		moduleapi.ViaDashboard: {http.StatusPreconditionRequired, "This session runs on OpenRouter. " +
			"Add an OpenRouter API key in Settings, or ask an admin to install the shared one."},
		moduleapi.ViaSpawner: {http.StatusPreconditionRequired, "This vessel runs on OpenRouter. " +
			"Add an OpenRouter API key in Settings, or ask an admin to install the shared one."},
		moduleapi.ViaDecomposition: {http.StatusBadRequest, `"openrouter/x/y" runs on OpenRouter — add an OpenRouter API key ` +
			"in Settings → Credentials, or ask an admin to install the shared one"},
	}
	for via, w := range want {
		keys := host.AgentKeys(moduleapi.AgentSelection{Model: "openrouter/x/y"}, via)
		if len(keys) != 1 || keys[0].Kind != "openrouter" || keys[0].Label != "OpenRouter" {
			t.Fatalf("%s: keys = %+v", via, keys)
		}
		if m := keys[0].Missing; m.Status != w.status || m.Code != "needs_openrouter_key" || m.Message != w.msg {
			t.Errorf("%s: missing = %+v, want %d %q", via, m, w.status, w.msg)
		}
	}
}

// Every vessel asks for the OpenRouter key, so its tools can reach OpenRouter whatever model it runs.
func TestEveryVesselAsksForTheKey(t *testing.T) {
	host := moduletest.New(t, New())
	if got := host.CreateVessel("session-x", "a@example.com").Keys; !slices.Equal(got, []string{"openrouter"}) {
		t.Fatalf("keys = %v, want the OpenRouter key", got)
	}
}

// OpenCode's descriptor, adapter and harness directory agree, and its operator surface matches the golden.
func TestHarnessContract(t *testing.T) {
	d := New().Manifest().Harnesses[0]
	harnesstest.Check(t, d, "image/harnesses/opencode")
	harnesstest.AssertGolden(t, d.Adapter, "testdata/opencode.golden.json")
}

// upstream serves catalogBody, or fails with status once failing is set.
func upstream(t *testing.T) (*Catalog, *bool) {
	t.Helper()
	failing := false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if failing {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		_, _ = w.Write([]byte(catalogBody))
	}))
	t.Cleanup(srv.Close)
	c := NewCatalog(srv.Client(), time.Hour)
	c.url = srv.URL
	return c, &failing
}

var viewer = &moduleapi.Viewer{UserID: "u-a", Email: "a@example.com", Surface: moduleapi.SurfaceDashboard}

// The route answers exactly as the core handler did: same JSON bytes, cache headers, 503 and 405.
func TestModelsRoute(t *testing.T) {
	c, failing := upstream(t)
	fetched := time.Date(2026, 10, 18, 9, 0, 0, 0, time.UTC)
	c.now = func() time.Time { return fetched }
	host := moduletest.New(t, module{catalog: func() *Catalog { return c }})

	*failing = true
	rec := host.Do(viewer, http.MethodGet, "/api/models/openrouter", "")
	if rec.Code != http.StatusServiceUnavailable || rec.Header().Get("Content-Type") != "application/json" ||
		rec.Body.String() != `{"error":"catalog_unavailable","message":"could not reach the OpenRouter model catalog; try again shortly"}`+"\n" {
		t.Fatalf("never fetched: %d %v %q", rec.Code, rec.Header(), rec.Body)
	}

	*failing = false
	rec = host.Do(viewer, http.MethodGet, "/api/models/openrouter", "")
	want := `{"models":[` +
		`{"id":"anthropic/claude-opus-5","name":"Anthropic: Claude Opus 5","contextLength":200000,` +
		`"promptPrice":5,"completionPrice":25,"free":false},` +
		`{"id":"vendor/free-model","name":"Vendor: Free","contextLength":32000,"promptPrice":0,"completionPrice":0,"free":true}],` +
		`"fetchedAt":"2026-10-18T09:00:00Z","stale":false}` + "\n"
	if rec.Code != http.StatusOK || rec.Body.String() != want {
		t.Fatalf("fresh: %d %q, want %q", rec.Code, rec.Body, want)
	}
	if got := rec.Header().Get("Cache-Control"); got != "private, max-age=300" || rec.Header().Get("Content-Type") != "application/json" {
		t.Errorf("fresh headers = %v", rec.Header())
	}

	c.now = func() time.Time { return fetched.Add(2 * time.Hour) }
	*failing = true
	rec = host.Do(viewer, http.MethodGet, "/api/models/openrouter", "")
	if rec.Code != http.StatusOK || !strings.HasSuffix(rec.Body.String(), `"fetchedAt":"2026-10-18T09:00:00Z","stale":true}`+"\n") ||
		rec.Header().Get("Cache-Control") != "private, max-age=30" {
		t.Errorf("stale: %d %v %q", rec.Code, rec.Header(), rec.Body)
	}

	rec = host.Do(viewer, http.MethodPost, "/api/models/openrouter", "")
	if rec.Code != http.StatusMethodNotAllowed || rec.Body.String() != "method not allowed\n" {
		t.Errorf("POST: %d %q, want the plain-text 405", rec.Code, rec.Body)
	}
}

// A deployment's endpoint is parsed once at boot: its prefix runs without the OpenRouter key, only its
// listed models validate, and a config the pod could not run refuses.
func TestEndpointConfig(t *testing.T) {
	const local = `[{"id":"local","name":"Local vLLM","baseURL":"http://vllm:8000/v1","models":[{"id":"qwen3-coder"}]}]`
	for _, tc := range []struct {
		name, raw, wantErr string
	}{
		{"none", "", ""},
		{"one endpoint", local, ""},
		{"not JSON", "{", "POSEIDON_OPENCODE_PROVIDERS"},
		{"two endpoints", `[{"id":"a","models":[{"id":"m"}]},{"id":"b","models":[{"id":"m"}]}]`, "at most one"},
		{"bad id", `[{"id":"Local","models":[{"id":"m"}]}]`, "lower-case"},
		{"openrouter's id", `[{"id":"openrouter","models":[{"id":"m"}]}]`, "OpenRouter's own"},
		{"no models", `[{"id":"local","models":[]}]`, "no models"},
		{"repeated model", `[{"id":"local","models":[{"id":"m"},{"id":"m"}]}]`, "repeated"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := parseEndpoints(tc.raw)
			if (err == nil) != (tc.wantErr == "") || (err != nil && !strings.Contains(err.Error(), tc.wantErr)) {
				t.Fatalf("err = %v, want %q", err, tc.wantErr)
			}
		})
	}

	eps, _ := parseEndpoints(local)
	m := module{catalog: func() *Catalog { return NewCatalog(nil, 0) }, endpoints: eps}
	man := m.Manifest()
	if !slices.Equal(man.Agents.ModelPrefixes, []string{"openrouter/", "local/"}) ||
		man.Harnesses[0].DefaultModel != "" || man.Harnesses[0].ExclusiveModelPrefix != "local/" {
		t.Fatalf("manifest = %+v %+v", man.Agents, man.Harnesses[0])
	}
	host := moduletest.New(t, m)
	for _, tc := range []struct {
		model    string
		keys     int
		validErr string
	}{
		{"local/qwen3-coder", 0, ""},
		{"", 0, ""},
		{"openrouter/x/y", 1, ""},
		{"local/unlisted", 0, "not a model the local endpoint lists"},
		{"other/m", 1, "needs an openrouter/ or local/ id"},
	} {
		if got := host.AgentKeys(moduleapi.AgentSelection{Harness: "opencode", Model: tc.model}, moduleapi.ViaDashboard); len(got) != tc.keys {
			t.Errorf("%q mounts %v, want %d keys", tc.model, got, tc.keys)
		}
		if tc.model == "" {
			continue
		}
		err := man.Harnesses[0].ValidateModel("", tc.model)
		if (err == nil) != (tc.validErr == "") || (err != nil && !strings.Contains(err.Error(), tc.validErr)) {
			t.Errorf("validate %q = %v, want %q", tc.model, err, tc.validErr)
		}
	}

	// OpenRouter unreachable still serves the endpoint's models.
	c, failing := upstream(t)
	*failing = true
	m.catalog = func() *Catalog { return c }
	rec := moduletest.New(t, m).Do(viewer, http.MethodGet, "/api/models/openrouter", "")
	want := `{"models":[],"fetchedAt":"0001-01-01T00:00:00Z","stale":true,` +
		`"providers":[{"id":"local","name":"Local vLLM","models":[{"id":"qwen3-coder"}]}]}` + "\n"
	if rec.Code != http.StatusOK || rec.Body.String() != want {
		t.Errorf("endpoint catalog: %d %q, want %q", rec.Code, rec.Body, want)
	}
}

// A vessel's logins name the OpenRouter key it mounts, the owner's or the shared one, main only when its
// model runs on OpenRouter.
func TestLogins(t *testing.T) {
	ref := func(secret string) poseidonv1alpha1.CredentialRef {
		return poseidonv1alpha1.CredentialRef{SecretRef: secret, EnvMapping: map[string]string{"k": openrouterapi.KeyEnv}}
	}
	vessel := func(name string, refs ...poseidonv1alpha1.CredentialRef) *poseidonv1alpha1.Vessel {
		return &poseidonv1alpha1.Vessel{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "poseidon"},
			Spec: poseidonv1alpha1.VesselSpec{CredentialRefs: refs}}
	}
	users := &moduletest.MemUsers{}
	ann, err := users.Ensure(t.Context(), "ann@example.com", "Ann")
	if err != nil {
		t.Fatal(err)
	}
	cluster := &moduletest.Cluster{K8s: k8stest.NewBuilder().WithObjects(
		vessel("ves-own", ref("person-"+ann.ID)), vessel("ves-shared", ref("poseidon-shared")), vessel("ves-none"),
	).Build()}
	host := moduletest.New(t, New(), moduletest.WithCluster(cluster), moduletest.WithUsers(users))
	if err := host.PersonCredentials().Mutate(t.Context(), ann.ID, func(k map[string][]byte) error {
		k["openrouter-x"] = []byte("x")
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		vessel, model, want string
	}{
		{"ves-own", "openrouter/x/y", "ann@example.com personal main"},
		{"ves-shared", "claude-opus-5-5", "Shared key shared "},
		{"ves-none", "openrouter/x/y", ""},
	} {
		rows, err := host.SessionLogins()[0](t.Context(), moduleapi.Viewer{},
			moduleapi.LoginVessel{Name: tc.vessel, Sel: moduleapi.AgentSelection{Model: tc.model}})
		if err != nil {
			t.Fatal(err)
		}
		got := ""
		for _, r := range rows {
			main := ""
			if r.Main {
				main = "main"
			}
			got = r.Account + " " + r.Mode + " " + main
		}
		if got != tc.want {
			t.Errorf("%s: logins = %q, want %q", tc.vessel, got, tc.want)
		}
	}
}

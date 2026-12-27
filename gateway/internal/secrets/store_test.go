package secrets

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/RapidataAI/poseidon-core/gateway/internal/agents"
	"github.com/RapidataAI/poseidon-core/pkg/k8stest"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// A module's harness names the personal credentials only the user layer may set.
func init() {
	agents.Describe("fake", moduleapi.AgentIDs{Harnesses: []string{"fake"}},
		[]moduleapi.Harness{{ID: "fake", UserOnlySecrets: []string{"FAKE_AUTH_JSON", "OTHER_AUTH_JSON"}}})
}

type fakeDir struct {
	admins map[string]bool
}

func (d fakeDir) Can(_ context.Context, email string, _ moduleapi.Permission) bool {
	return d.admins[email]
}

const ns = "poseidon"

func newStore(t *testing.T, objs ...client.Object) *Store {
	t.Helper()
	k8s := k8stest.NewClient(objs...)
	st := NewStore(k8s, ns, fakeDir{admins: map[string]bool{"admin@example.com": true}})
	st.ManagedSecret = managedSecret
	return st
}

const managedSecret = "poseidon-org-env"

func managedOrg(data map[string]string) *corev1.Secret {
	sec := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: managedSecret, Namespace: ns}, Data: map[string][]byte{}}
	for k, v := range data {
		sec.Data[k] = []byte(v)
	}
	return sec
}

func TestResolvePrecedence(t *testing.T) {
	ctx := context.Background()
	s := newStore(t, managedOrg(map[string]string{"SENTRY_ACCESS_TOKEN": "org-managed", "MANAGED_ONLY": "h",
		"POSEIDON_MANAGED_EXAMPLE": "set-by-iac"}))
	must := func(l Layer, name, v string) {
		t.Helper()
		if _, err := s.Set(ctx, l, name, v, "x@example.com"); err != nil {
			t.Fatal(err)
		}
	}
	must(Org(), "MONGO_URL", "org")
	must(Org(), "METRICS_API_KEY", "metrics")
	must(User("jordan@example.com"), "MONGO_URL", "jordan")
	must(User("jordan@example.com"), "SENTRY_ACCESS_TOKEN", "mine")

	env, err := s.Resolve(ctx, "jordan@example.com")
	if err != nil {
		t.Fatal(err)
	}
	// Infrastructure is reviewed IaC, so a reserved name it sets still reaches sessions.
	want := map[string]string{"MONGO_URL": "jordan", "SENTRY_ACCESS_TOKEN": "mine", "MANAGED_ONLY": "h", "METRICS_API_KEY": "metrics",
		"POSEIDON_MANAGED_EXAMPLE": "set-by-iac"}
	for k, v := range want {
		if env[k] != v {
			t.Errorf("%s = %q, want %q", k, env[k], v)
		}
	}

	names, err := s.Names(ctx, "jordan@example.com")
	if err != nil {
		t.Fatal(err)
	}
	for k := range want {
		if !names[k] {
			t.Errorf("Names misses %s", k)
		}
	}
	if len(names) != len(env) {
		t.Errorf("Names = %v, want the names Resolve returns", names)
	}

	if err := s.Delete(ctx, User("jordan@example.com"), "MONGO_URL"); err != nil {
		t.Fatal(err)
	}
	env, _ = s.Resolve(ctx, "jordan@example.com")
	if env["MONGO_URL"] != "org" {
		t.Errorf("MONGO_URL = %q, want the org's once jordan's own is gone", env["MONGO_URL"])
	}
}

func TestSetRefusals(t *testing.T) {
	ctx := context.Background()
	s := newStore(t, managedOrg(map[string]string{"SENTRY_ACCESS_TOKEN": "x"}))
	cases := []struct {
		l    Layer
		name string
		val  string
		want error
	}{
		{Org(), "POSEIDON_AUTH_TOKEN", "v", ErrReserved},
		{Org(), "FAKE_AUTH_JSON", "v", ErrReserved},
		{Org(), "OTHER_AUTH_JSON", "v", ErrReserved},
		{Org().ForRun(), "FAKE_AUTH_JSON", "v", ErrReserved},
		{Org().ForRun(), "OTHER_AUTH_JSON", "v", ErrReserved},
		{User("a@example.com"), "GITHUB_TOKEN", "v", ErrReserved},
		{User("a@example.com"), "GITLAB_TOKEN", "v", ErrReserved},
		{User("a@example.com"), "GL_TOKEN", "v", ErrReserved},
		{User("a@example.com"), "GITEA_TOKEN", "v", ErrReserved},
		{User("a@example.com"), "FORGEJO_TOKEN", "v", ErrReserved},
		{User("a@example.com"), "VCS_TOKEN", "v", ErrReserved},
		{User("a@example.com"), "POSEIDON_MANAGED_EXAMPLE", "v", ErrReserved},
		{User("a@example.com"), "path", "v", ErrReserved},
		{User("a@example.com"), "1BAD", "v", ErrInvalidName},
		{User("a@example.com"), "OK", "", ErrInvalidValue},
		{User("a@example.com"), "OK", " \r\n", ErrInvalidValue},
		{Org(), "SENTRY_ACCESS_TOKEN", "v", ErrManaged},
	}
	for _, c := range cases {
		if _, err := s.Set(ctx, c.l, c.name, c.val, "a@example.com"); !errors.Is(err, c.want) {
			t.Errorf("Set(%s, %s) = %v, want %v", c.l, c.name, err, c.want)
		}
	}
	if _, err := s.Set(ctx, User("a@example.com"), "SENTRY_ACCESS_TOKEN", "override", "a@example.com"); err != nil {
		t.Errorf("a user may override a managed org name: %v", err)
	}
	for _, personal := range []string{"FAKE_AUTH_JSON", "OTHER_AUTH_JSON"} {
		if _, err := s.Set(ctx, User("a@example.com"), personal, `{"token":"mine"}`, "a@example.com"); err != nil {
			t.Errorf("Set(user, %s): %v", personal, err)
		}
	}
	// Pre-existing org or managed org copies of user-only secrets must never be delivered.
	staleOrg := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: Org().secretName(), Namespace: ns},
		Data:       map[string][]byte{"OTHER_AUTH_JSON": []byte(`{"token":"org"}`)},
	}
	s2 := newStore(t, managedOrg(map[string]string{"FAKE_AUTH_JSON": `{"token":"managed"}`}), staleOrg)
	env, err := s2.Resolve(ctx, "bob@example.com")
	if err != nil {
		t.Fatal(err)
	}
	for _, personal := range []string{"FAKE_AUTH_JSON", "OTHER_AUTH_JSON"} {
		if _, ok := env[personal]; ok {
			t.Errorf("Resolve leaked org-level %s", personal)
		}
	}
}

func TestAuthorize(t *testing.T) {
	ctx := context.Background()
	s := newStore(t)
	cases := []struct {
		caller string
		l      Layer
		ok     bool
	}{
		{"ana@example.com", User("ana@example.com"), true},
		{"ana@example.com", User("jordan@example.com"), false},
		{"ana@example.com", Org(), false},
		{"admin@example.com", Org(), true},
	}
	for _, c := range cases {
		err := s.Authorize(ctx, c.caller, c.l)
		if (err == nil) != c.ok {
			t.Errorf("Authorize(%s, %s) = %v, want ok=%v", c.caller, c.l, err, c.ok)
		}
	}
}

func TestListMarksWinner(t *testing.T) {
	ctx := context.Background()
	s := newStore(t, managedOrg(map[string]string{"SENTRY_ACCESS_TOKEN": "abc"}))
	if _, err := s.Set(ctx, User("jordan@example.com"), "SENTRY_ACCESS_TOKEN", "my-own-token-0d4e", "jordan@example.com"); err != nil {
		t.Fatal(err)
	}
	es, err := s.List(ctx, "jordan@example.com")
	if err != nil {
		t.Fatal(err)
	}
	if len(es) != 2 {
		t.Fatalf("entries = %+v", es)
	}
	if es[0].Layer != "user" || !es[0].Winning || es[0].Hint != "••••0d4e" || es[0].SetBy != "jordan@example.com" {
		t.Errorf("user entry = %+v", es[0])
	}
	if es[1].Layer != "org" || es[1].Winning || es[1].Source != SourceManaged || es[1].Hint != "••••" {
		t.Errorf("managed entry = %+v", es[1])
	}
}

func TestSplitPath(t *testing.T) {
	for _, c := range []struct {
		path, layer, name string
		bad               bool
	}{
		{"org/MONGO_URL", "org", "MONGO_URL", false},
		{"user/X", "user", "X", false},
		{"team/growth/METRICS", "", "", true},
		{"nope/X", "", "", true},
		{"user/A/B", "", "", true},
	} {
		l, name, err := SplitPath(c.path, "me@example.com")
		if (err != nil) != c.bad || (!c.bad && (l.String() != c.layer || name != c.name)) {
			t.Errorf("SplitPath(%q) = %s, %q, %v", c.path, l, name, err)
		}
	}
}

// Run secrets live beside the session ones and never mix with them: sessions resolve none, runs only
// theirs (user > org), List marks each target's own winner, and a name that redirects a run is refused.
func TestRunTarget(t *testing.T) {
	ctx := context.Background()
	s := newStore(t, managedOrg(map[string]string{"HF_TOKEN": "managed-read"}))
	const riley = "riley@example.com"
	l, name, err := SplitPath("run/user/HF_TOKEN", riley)
	if err != nil || !l.Run || l.UserID != riley || name != "HF_TOKEN" {
		t.Fatalf("SplitPath = %+v %q %v", l, name, err)
	}
	for _, w := range []struct {
		l       Layer
		name, v string
	}{
		{User(riley), "HF_TOKEN", "session-read"},
		{User(riley), "SENTRY_TOKEN", "sentry"},
		{User(riley), "HTTPS_PROXY", "http://proxy"},
		{Org().ForRun(), "HF_TOKEN", "org-write"},
		{User(riley).ForRun(), "HF_TOKEN", "mine-write"},
		{Org().ForRun(), "WANDB_API_KEY", "wandb"},
	} {
		if _, err := s.Set(ctx, w.l, w.name, w.v, riley); err != nil {
			t.Fatalf("Set(%+v, %s): %v", w.l, w.name, err)
		}
	}
	for _, bad := range []string{"HTTPS_PROXY", "KUBECONFIG", "PIP_INDEX_URL", "POSEIDON_RUN_ID"} {
		if _, err := s.Set(ctx, User(riley).ForRun(), bad, "v", riley); !errors.Is(err, ErrReserved) {
			t.Errorf("run secret %s: err = %v, want ErrReserved", bad, err)
		}
	}

	session, _ := s.Resolve(ctx, riley)
	if session["HF_TOKEN"] != "session-read" || session["WANDB_API_KEY"] != "" {
		t.Errorf("session env = %v, want only session values", session)
	}
	run, _ := s.ResolveRun(ctx, riley)
	if run["HF_TOKEN"] != "mine-write" || run["WANDB_API_KEY"] != "wandb" || len(run) != 2 {
		t.Errorf("run env = %v, want the user's HF_TOKEN over the org's, and no managed session value", run)
	}
	carried, _ := s.RunEnv(ctx, riley)
	if carried["HF_TOKEN"] != "mine-write" || carried["WANDB_API_KEY"] != "wandb" {
		t.Errorf("RunEnv = %v, want the run values over the session ones", carried)
	}
	if carried["SENTRY_TOKEN"] != "sentry" || carried["HTTPS_PROXY"] != "" {
		t.Errorf("RunEnv = %v, want session values carried over except names a run refuses", carried)
	}
	listed, _ := s.RunSecrets(ctx, riley)
	if len(listed) != 2 || listed[0].Name != "HF_TOKEN" || listed[0].Layer != "user" || !listed[0].ReplacesSession || listed[1].ReplacesSession {
		t.Errorf("RunSecrets = %+v", listed)
	}
	entries, _ := s.List(ctx, riley)
	won := map[string]string{}
	for _, e := range entries {
		if e.Winning {
			won[e.Target+"/"+e.Name] = e.Layer
		}
	}
	if won["session/HF_TOKEN"] != "user" || won["run/HF_TOKEN"] != "user" || won["run/WANDB_API_KEY"] != "org" {
		t.Errorf("winners = %v", won)
	}
	if entries[len(entries)-1].Target != TargetRun {
		t.Errorf("List must order sessions before runs: %+v", entries)
	}
	sessions, _ := s.ListSessions(ctx, riley)
	if len(sessions) == 0 || slices.ContainsFunc(sessions, func(e Entry) bool { return e.Target != TargetSession }) {
		t.Errorf("ListSessions = %+v, want the session entries alone", sessions)
	}
}

type ctxSpyK8s struct {
	client.Client
	key     any
	seenVal any
}

func (c *ctxSpyK8s) Get(ctx context.Context, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
	if v := ctx.Value(c.key); v != nil {
		c.seenVal = v
	}
	return c.Client.Get(ctx, key, obj, opts...)
}

func TestStoreStripsContextValuesBeforeK8s(t *testing.T) {
	type ctxKey struct{}
	s := newStore(t)
	spy := &ctxSpyK8s{Client: s.k8s, key: ctxKey{}}
	s.k8s = spy
	ctx := context.WithValue(context.Background(), ctxKey{}, "trace")
	if _, err := s.Names(ctx, "alice@example.com"); err != nil {
		t.Fatalf("Names = %v", err)
	}
	if spy.seenVal != nil {
		t.Fatalf("caller context value leaked into secrets k8s Get: %v", spy.seenVal)
	}
}

func TestValidRunNameSharesRunEnvPolicy(t *testing.T) {
	for _, bad := range []string{"GOENV", "PKG_CONFIG", "GCC_EXEC_PREFIX", "COMPILER_PATH", "TAR_OPTIONS", "RIPGREP_CONFIG_PATH", "_PYTHON_SYSCONFIGDATA_NAME", "_PYTHON_SYSCONFIGDATA_PATH", "KUBERC", "RUSTC_WORKSPACE_WRAPPER", "OPENSSL_CONF", "CURL_HOME", "SHELLOPTS", "XDG_CONFIG_DIRS", "TERRAFORM_CONFIG"} {
		if err := ValidRunName(bad); !errors.Is(err, ErrReserved) {
			t.Errorf("ValidRunName(%q) = %v, want ErrReserved", bad, err)
		}
	}
	s := newStore(t)
	ctx := context.Background()
	runLayer := User("alice@example.com").ForRun()
	allowlisted := []string{
		"MY_API_TOKEN", "DATABASE_URL", "DOCKER_TOKEN", "SENTRY_AUTH_TOKEN",
		"CARGO_REGISTRY_TOKEN", "UV_PUBLISH_TOKEN", "NUGET_AUTH_TOKEN",
		"NPM_CONFIG_TOKEN", "CLOUDSDK_AUTH_ACCESS_TOKEN",
	}
	for _, okName := range allowlisted {
		if err := ValidRunName(okName); err != nil {
			t.Errorf("ValidRunName(%q) = %v, want nil", okName, err)
		}
		if _, err := s.Set(ctx, runLayer, okName, "val-"+okName, "alice@example.com"); err != nil {
			t.Errorf("Store.Set(%q) = %v, want nil", okName, err)
		}
	}
	gotEnv, err := s.RunEnv(ctx, "alice@example.com")
	if err != nil {
		t.Fatalf("Store.RunEnv = %v", err)
	}
	for _, okName := range allowlisted {
		if gotEnv[okName] != "val-"+okName {
			t.Errorf("Store.RunEnv[%q] = %q, want %q", okName, gotEnv[okName], "val-"+okName)
		}
	}
}

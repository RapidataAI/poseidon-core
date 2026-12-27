package writerunsapi

import (
	"bytes"
	"context"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi/moduletest"
)

func registerStaticTestProviders(t *testing.T, reg *Registry, env map[string]string) {
	t.Helper()
	p := NewStaticProvider(envFunc(env),
		Definition{
			Name:              "db:write",
			Scope:             ScopeRequired,
			Phase:             1,
			Summary:           "write to named DB",
			NeverDoes:         "drop DB",
			EnvKeys:           []string{"DB_URI"},
			ScopeAllowlistEnv: "POSEIDON_RUN_DB_WRITE_SCOPES",
		},
		Definition{
			Name:      "queue:write",
			Scope:     ScopeNone,
			Phase:     1,
			Summary:   "publish to queue",
			NeverDoes: "delete exchanges",
			EnvKeys:   []string{"QUEUE_URL"},
		},
	)
	if err := reg.Register("test", p); err != nil {
		t.Fatal(err)
	}
}

func TestParseCapability(t *testing.T) {
	env := map[string]string{"POSEIDON_RUN_CREDENTIALS_DIR": t.TempDir()}
	reg := NewRegistry(envFunc(env))
	registerStaticTestProviders(t, reg, env)

	t.Run("unscoped", func(t *testing.T) {
		ref, err := reg.ParseCapability("queue:write")
		if err != nil || ref.Name != "queue:write" || ref.Scope != "" || ref.String() != "queue:write" {
			t.Fatalf("got %+v, %v", ref, err)
		}
	})
	t.Run("scoped round-trips", func(t *testing.T) {
		ref, err := reg.ParseCapability("db:write->ordersDb")
		if err != nil || ref.Scope != "ordersDb" || ref.String() != "db:write->ordersDb" {
			t.Fatalf("got %+v, %v", ref, err)
		}
	})
	t.Run("unicode arrow accepted", func(t *testing.T) {
		ref, err := reg.ParseCapability("db:write→ordersDb")
		if err != nil || ref.String() != "db:write->ordersDb" {
			t.Fatalf("got %+v, %v", ref, err)
		}
	})
	rejects := []struct{ in, want string }{
		{"", "empty"},
		{"stripe:charge", "unknown capability"},
		{"db:write", "requires a scope"},
		{"queue:write->vhost", "takes no scope"},
		{"db:write->has space", "invalid scope"},
		{"db:write->" + strings.Repeat("x", 100), "invalid scope"},
		{"noop->scope", "takes no scope"},
		{"gcs:write->bucket", "unknown capability"},
		{"mongo:write->db", "unknown capability"},
	}
	for _, tc := range rejects {
		t.Run("rejects "+tc.in, func(t *testing.T) {
			_, err := reg.ParseCapability(tc.in)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("ParseCapability(%q) = %v, want %q", tc.in, err, tc.want)
			}
		})
	}
}

func TestParseCapabilitiesDedupesAndIsSubset(t *testing.T) {
	env := map[string]string{"POSEIDON_RUN_CREDENTIALS_DIR": t.TempDir()}
	reg := NewRegistry(envFunc(env))
	registerStaticTestProviders(t, reg, env)

	refs, err := reg.ParseCapabilities([]string{"noop", "noop", "queue:write"})
	if err != nil || len(refs) != 2 || refs[0].Name != CapNoop {
		t.Fatalf("got %v, %v", refs, err)
	}
	proposed, _ := reg.ParseCapabilities([]string{"db:write->ordersDb", "queue:write"})
	narrowed, _ := reg.ParseCapabilities([]string{"queue:write"})
	widened, _ := reg.ParseCapabilities([]string{"db:write->ordersDb", "queue:write", "noop"})
	rescoped, _ := reg.ParseCapabilities([]string{"db:write->otherDb"})
	if !IsSubset(narrowed, proposed) || IsSubset(widened, proposed) || IsSubset(rescoped, proposed) {
		t.Fatal("IsSubset check failed")
	}
}

func TestStaticProviderLiveProbeScopeAndAudit(t *testing.T) {
	dir := t.TempDir()
	env := map[string]string{
		"POSEIDON_RUN_CREDENTIALS_DIR": dir,
		"POSEIDON_RUN_DB_WRITE_SCOPES": "ordersDb, billingDb",
	}
	reg := NewRegistry(envFunc(env))
	registerStaticTestProviders(t, reg, env)

	// Initially absent, then live-probed once mounted without rebuilding the provider.
	if ok, _ := reg.Available(Ref{Name: "queue:write"}); ok {
		t.Fatal("absent credential should be unavailable")
	}
	if err := os.MkdirAll(filepath.Join(dir, "queue-write"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "queue-write", "QUEUE_URL"), []byte("   \n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if ok, why := reg.Available(Ref{Name: "queue:write"}); ok || !strings.Contains(why, "empty") {
		t.Fatalf("blank cred = %v %q", ok, why)
	}
	var buf bytes.Buffer
	reg.AuditCredentials(slog.New(slog.NewTextHandler(&buf, nil)))
	if !strings.Contains(buf.String(), "empty") {
		t.Fatalf("AuditCredentials log = %q, want empty warning", buf.String())
	}

	// Write valid credentials for both capabilities.
	if err := os.WriteFile(filepath.Join(dir, "queue-write", "QUEUE_URL"), []byte("amqp://writer\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, "db-write"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "db-write", "DB_URI"), []byte("postgres://writer"), 0o600); err != nil {
		t.Fatal(err)
	}
	if ok, why := reg.Available(Ref{Name: "queue:write"}); !ok {
		t.Fatalf("live probe after mount failed: %q", why)
	}

	// Case-insensitive allowlist enforced in both ValidateFor and Resolve.
	allowed, _ := reg.ParseCapabilities([]string{"db:write->ordersdb"})
	if err := reg.ValidateFor(context.Background(), moduleapi.Person{ID: "u-test", Email: "ada@example.com"}, allowed); err != nil {
		t.Fatalf("ValidateFor allowed scope: %v", err)
	}
	res, err := reg.Resolve(context.Background(), moduleapi.Person{ID: "ada@example.com", Email: "ada@example.com"}, allowed, nil)
	if err != nil || res.Env["DB_URI"] != "postgres://writer" || res.Env["POSEIDON_RUN_SCOPE_DB_WRITE"] != "ordersdb" {
		t.Fatalf("Resolve allowed = %+v, %v", res, err)
	}
	denied, _ := reg.ParseCapabilities([]string{"db:write->otherDb"})
	if err := reg.ValidateFor(context.Background(), moduleapi.Person{ID: "u-test", Email: "ada@example.com"}, denied); err == nil || !strings.Contains(err.Error(), "may not name scope") {
		t.Fatalf("ValidateFor denied scope = %v", err)
	}
	if _, err := reg.Resolve(context.Background(), moduleapi.Person{ID: "ada@example.com", Email: "ada@example.com"}, denied, nil); err == nil {
		t.Fatal("Resolve denied scope succeeded, want error")
	}

	cat := reg.Catalog()
	if len(cat) != 3 || cat[0].Name != CapNoop || !cat[0].Available {
		t.Fatalf("Catalog = %+v", cat)
	}
	if !slices.ContainsFunc(cat, func(e CatalogEntry) bool { return e.Name == "db:write" && e.Available && len(e.Scopes) == 2 }) {
		t.Fatalf("Catalog missing db:write scopes: %+v", cat)
	}
}

// Core's list registers providers by default, so a deployment that registers its own of the same capability keeps it.
func TestADefaultProviderGivesWay(t *testing.T) {
	provider := func(summary string) Provider {
		return NewStaticProvider(envFunc(nil), Definition{Name: "queue:write", Phase: 1, Summary: summary, EnvKeys: []string{"URL"}})
	}
	defaults := NewStaticProvider(envFunc(nil), Definition{Name: "queue:write", Summary: "core's"}, Definition{Name: "mail:write", Summary: "core's"})
	reg := NewRegistry(envFunc(nil))
	if err := reg.RegisterDefault("write-runs", defaults); err != nil {
		t.Fatal(err)
	}
	catalog := func() map[string]string {
		got := map[string]string{}
		for _, c := range reg.Catalog() {
			got[c.Name] = c.Summary
		}
		return got
	}
	broken := NewStaticProvider(envFunc(nil), Definition{Name: "queue:write"}, Definition{Name: "bad name"})
	if err := reg.Register("acme", broken); err == nil || catalog()["queue:write"] != "core's" {
		t.Errorf("a refused registration took core's default: %v, %v", err, catalog())
	}
	if err := reg.Register("acme", provider("acme's")); err != nil {
		t.Fatal(err)
	}
	if got := catalog(); got["queue:write"] != "acme's" || got["mail:write"] != "core's" || len(got) != 3 {
		t.Errorf("Catalog = %v, want acme's queue:write beside core's mail:write", got)
	}
	if err := reg.Register("other", provider("other's")); err == nil {
		t.Error("a second module took a capability a module already registered")
	}
}

// A capability that names a scope variable grants nothing while that variable is empty.
func TestAnEmptyScopeAllowlistRefusesEveryScope(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "db-write"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "db-write", "DB_URI"), []byte("postgres://writer"), 0o600); err != nil {
		t.Fatal(err)
	}
	env := map[string]string{"POSEIDON_RUN_CREDENTIALS_DIR": dir, "POSEIDON_RUN_DB_WRITE_SCOPES": " , "}
	reg := NewRegistry(envFunc(env))
	registerStaticTestProviders(t, reg, env)
	refs, err := reg.ParseCapabilities([]string{"db:write->ordersDb"})
	if err != nil {
		t.Fatal(err)
	}
	if ok, why := reg.Available(refs[0]); ok || !strings.Contains(why, "POSEIDON_RUN_DB_WRITE_SCOPES names no scope") {
		t.Errorf("Available = %v %q", ok, why)
	}
	if _, err := reg.Resolve(t.Context(), moduleapi.Person{ID: "u"}, refs, nil); err == nil {
		t.Error("a claim got the credential for a scope no allowlist names")
	}
}

type carried struct {
	moduletest.SecretNames
	env map[string]string
}

func (f carried) RunEnv(context.Context, string) (map[string]string, error) {
	return maps.Clone(f.env), nil
}

func TestResolveCarriesTheAuthorsSecretsAndNoopPassthrough(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "queue-write"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "queue-write", "QUEUE_URL"), []byte("amqp://writer"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, "noop"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "noop", "READONLY_KEY"), []byte("ro-val\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	env := map[string]string{"POSEIDON_RUN_CREDENTIALS_DIR": dir}
	reg := NewRegistry(envFunc(env)).WithSecrets(carried{env: map[string]string{"HF_TOKEN": "hf_write", "QUEUE_URL": "amqp://reader"}})
	registerStaticTestProviders(t, reg, env)

	for _, c := range []struct {
		caps []string
		want map[string]string
	}{
		{[]string{"noop"}, map[string]string{"HF_TOKEN": "hf_write", "QUEUE_URL": "amqp://reader", "READONLY_KEY": "ro-val"}},
		{[]string{"queue:write"}, map[string]string{"HF_TOKEN": "hf_write", "QUEUE_URL": "amqp://writer"}},
	} {
		refs, _ := reg.ParseCapabilities(c.caps)
		res, err := reg.Resolve(context.Background(), moduleapi.Person{ID: "riley@example.com", Email: "riley@example.com"}, refs, nil)
		if err != nil || !maps.Equal(res.Env, c.want) {
			t.Errorf("%v: Resolve = %v, %v; want %v", c.caps, res.Env, err, c.want)
		}
	}
}

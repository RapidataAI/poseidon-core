package writerunsapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
	"github.com/RapidataAI/poseidon-core/pkg/runspec"
)

func envFunc(m map[string]string) func(string) string {
	return func(k string) string { return m[k] }
}

type fakeProvider struct {
	BaseProvider
	caps          []ProviderCapability
	validateErr   error
	mutateSpec    bool
	estimateMeta  string
	summary       string
	renderView    *AccessGrantView
	resolved      Resolved
	resolveErr    error
	audited       int
	validateCalls int
	lastGrants    []runspec.AccessGrant
}

func (f *fakeProvider) Catalog() []ProviderCapability { return f.caps }

func (f *fakeProvider) ValidateFor(_ context.Context, _ moduleapi.Person, _ []Ref) error {
	f.validateCalls++
	return f.validateErr
}

func (f *fakeProvider) ValidateAccess(
	_ context.Context, _ moduleapi.Person, _ []Ref, grants []runspec.AccessGrant,
) ([]runspec.AccessGrant, error) {
	f.lastGrants = slices.Clone(grants)
	out := make([]runspec.AccessGrant, len(grants))
	for i, g := range grants {
		canon, err := runspec.CanonicalizeGrant(g)
		if err != nil {
			return nil, err
		}
		out[i] = canon
	}
	return out, nil
}

func (f *fakeProvider) Estimate(_ context.Context, _ moduleapi.Person, _ []Ref, grants []runspec.AccessGrant) {
	for i := range grants {
		if f.mutateSpec && len(grants[i].Spec) > 0 {
			grants[i].Spec[0] = 'X'
		}
		if f.estimateMeta != "" {
			grants[i].Meta = json.RawMessage(f.estimateMeta)
		}
	}
}

func (f *fakeProvider) AccessSummary(_ []Ref, _ []runspec.AccessGrant) string { return f.summary }

func (f *fakeProvider) RenderAccess(_ []Ref, grant runspec.AccessGrant) (AccessGrantView, bool) {
	if f.renderView == nil {
		return AccessGrantView{}, false
	}
	v := *f.renderView
	v.Kind = grant.Kind
	return v, true
}

func (f *fakeProvider) Resolve(_ context.Context, _ moduleapi.Person, _ []Ref, grants []runspec.AccessGrant) (Resolved, error) {
	f.lastGrants = slices.Clone(grants)
	if f.resolveErr != nil {
		return Resolved{}, f.resolveErr
	}
	return f.resolved, nil
}

func (f *fakeProvider) Audit(_ *slog.Logger) { f.audited++ }

func TestRegistryProviderLifecycleAndGuards(t *testing.T) {
	reg := NewRegistry(envFunc(map[string]string{"POSEIDON_RUN_CREDENTIALS_DIR": t.TempDir()}))
	custom := &fakeProvider{
		caps: []ProviderCapability{{
			Definition: Definition{
				Name:         "acme:write",
				Scope:        ScopeRequired,
				Phase:        1,
				Summary:      "write to acme",
				NeverDoes:    "delete tenants",
				EnvKeys:      []string{"ACME_TOKEN"},
				Minted:       true,
				ScopePattern: regexp.MustCompile(`^[a-z]+:(read|write)$`),
				GrantKinds:   []string{"acme-table"},
			},
			Available: true,
			APIHost:   "api.acme.example",
		}, {
			Definition: Definition{
				Name:      "acme:ping",
				Scope:     ScopeNone,
				Phase:     1,
				Summary:   "ping acme",
				NeverDoes: "write data",
			},
			Available: true,
		}},
		mutateSpec:   true,
		estimateMeta: `{"estimatedRows":42}`,
		summary:      "acme prod (1 table)",
		renderView: &AccessGrantView{
			Action:      "modify",
			Target:      "orders",
			Severity:    SeverityWrite,
			MetricLabel: "≈ rows",
			MetricValue: "42",
		},
		resolved: Resolved{
			Env:           map[string]string{"ACME_TOKEN": "tok-1"},
			ConnectorKeys: []string{"acme-db"},
		},
	}
	failedProv := &fakeProvider{
		caps: []ProviderCapability{{
			Definition: Definition{Name: "broken:write", Scope: ScopeNone, Phase: 1, GrantKinds: []string{"broken-kind"}},
			Available:  true,
		}},
	}

	if err := reg.RegisterRetired("acme", "legacy:write", "use acme:write instead"); err != nil {
		t.Fatalf("RegisterRetired: %v", err)
	}
	if _, err := reg.ParseCapability("legacy:write"); err == nil || !strings.Contains(err.Error(), "use acme:write instead") {
		t.Fatalf("retired ParseCapability = %v", err)
	}
	if err := reg.Register("acme", custom); err != nil {
		t.Fatalf("Register(acme): %v", err)
	}

	// Refuse invalid names, path-traversal env keys, core, retired, duplicate names, colliding slugs, and taken GrantKinds.
	for _, tc := range []struct {
		name string
		mod  string
		p    Provider
	}{
		{"core name", "m1", &fakeProvider{caps: []ProviderCapability{{Definition: Definition{Name: CapNoop}}}}},
		{"retired name", "m1", &fakeProvider{caps: []ProviderCapability{{Definition: Definition{Name: "legacy:write"}}}}},
		{"empty name", "m1", &fakeProvider{caps: []ProviderCapability{{Definition: Definition{Name: ""}}}}},
		{"traversal name", "m1", &fakeProvider{caps: []ProviderCapability{{Definition: Definition{Name: "a..b"}}}}},
		{"traversal env key", "m1", &fakeProvider{caps: []ProviderCapability{{Definition: Definition{Name: "safe:cap", EnvKeys: []string{"../other/SECRET"}}}}}},
		{"invalid grant kind", "m1", &fakeProvider{caps: []ProviderCapability{{Definition: Definition{Name: "safe:cap", GrantKinds: []string{"Bad Kind"}}}}}},
		{"duplicate cap", "dup", custom},
		{"slug collision", "m2", &fakeProvider{caps: []ProviderCapability{{Definition: Definition{Name: "acme-write"}}}}},
		{"grant kind collision", "m3", &fakeProvider{caps: []ProviderCapability{{Definition: Definition{Name: "other:write", GrantKinds: []string{"acme-table"}}}}}},
		{"nil provider", "m1", nil},
		{"empty module", "", custom},
	} {
		t.Run("refuse "+tc.name, func(t *testing.T) {
			if err := reg.Register(tc.mod, tc.p); err == nil {
				t.Fatalf("Register(%q) succeeded, want error", tc.name)
			}
		})
	}

	if err := reg.Register("broken", failedProv); err != nil {
		t.Fatalf("Register(broken): %v", err)
	}

	// Seal drops providers of failed modules (including their GrantKinds) and refuses later registrations.
	reg.Seal("broken")
	if !reg.Sealed() {
		t.Fatal("Sealed() = false after Seal")
	}
	if err := reg.Register("late", &fakeProvider{caps: []ProviderCapability{{Definition: Definition{Name: "late:write"}}}}); err == nil {
		t.Fatal("Register after Seal succeeded, want error")
	}
	if _, err := reg.ParseCapability("broken:write"); err == nil {
		t.Fatal("failed module's capability still parsed after Seal")
	}

	reg.AuditCredentials(slog.Default())
	if custom.audited != 1 || failedProv.audited != 0 {
		t.Fatalf("audited custom=%d failed=%d, want 1 and 0", custom.audited, failedProv.audited)
	}

	refs, err := reg.ParseCapabilities([]string{"acme:write->orders:write"})
	if err != nil {
		t.Fatalf("ParseCapabilities: %v", err)
	}
	if err := reg.ValidateFor(context.Background(), moduleapi.Person{ID: "u-test", Email: "ada@example.com"}, refs); err != nil {
		t.Fatalf("ValidateFor: %v", err)
	}

	rawGrant := runspec.AccessGrant{
		Kind: "acme-table",
		Spec: json.RawMessage(`{ "table": "orders", "actions": ["modify"] }`),
		Meta: json.RawMessage(`{"spoofed":true}`),
	}
	got, err := reg.ValidateAccess(context.Background(), moduleapi.Person{ID: "u-test", Email: "ada@example.com"}, refs, []runspec.AccessGrant{rawGrant})
	if err != nil || len(got) != 1 {
		t.Fatalf("ValidateAccess = %v, %v", got, err)
	}
	// ValidateAccess canonicalizes Spec and strips client-supplied Meta.
	wantSpec := `{"actions":["modify"],"table":"orders"}`
	if string(got[0].Spec) != wantSpec || len(got[0].Meta) != 0 {
		t.Fatalf("normalized grant = %+v", got[0])
	}
	// ValidateAccess must be idempotent on canonical grants.
	again, err := reg.ValidateAccess(context.Background(), moduleapi.Person{ID: "u-test", Email: "ada@example.com"}, refs, got)
	if err != nil || len(again) != 1 || string(again[0].Spec) != wantSpec {
		t.Fatalf("re-ValidateAccess = %+v, %v", again, err)
	}
	// Estimate populates Meta without allowing the provider to mutate Spec in place.
	reg.Estimate(context.Background(), moduleapi.Person{ID: "u-test", Email: "ada@example.com"}, refs, got)
	if string(got[0].Spec) != wantSpec || string(got[0].Meta) != `{"estimatedRows":42}` {
		t.Fatalf("after Estimate = %+v", got[0])
	}
	if s := reg.AccessSummary(refs, got); s != "acme prod (1 table)" {
		t.Fatalf("AccessSummary = %q", s)
	}
	views := reg.RenderAccess(refs, got)
	if len(views) != 1 || views[0].Kind != "acme-table" || views[0].Action != "modify" || views[0].MetricValue != "42" {
		t.Fatalf("RenderAccess = %+v", views)
	}
	// Unowned / unknown grant kind gets a high-visibility generic fallback view (1:1).
	fallback := reg.RenderAccess(refs, []runspec.AccessGrant{{Kind: "retired-kind", Spec: json.RawMessage(`{"id":1}`)}})
	if len(fallback) != 1 || fallback[0].Severity != SeverityDestructive || fallback[0].Target != `{"id":1}` {
		t.Fatalf("fallback RenderAccess = %+v", fallback)
	}
	res, err := reg.Resolve(context.Background(), moduleapi.Person{ID: "ada@example.com", Email: "ada@example.com"}, refs, got)
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	if res.Env["ACME_TOKEN"] != "tok-1" || !slices.Equal(res.ConnectorKeys, []string{"acme-db"}) {
		t.Fatalf("Resolve = %+v", res)
	}

	// Narrowing away acme:write to acme:ping (same provider, does not declare acme-table) refuses the grant in both ValidateAccess and Resolve.
	pingRefs, err := reg.ParseCapabilities([]string{"acme:ping"})
	if err != nil {
		t.Fatal(err)
	}
	var accessErr *AccessError
	if _, err := reg.ValidateAccess(context.Background(), moduleapi.Person{ID: "u-test", Email: "ada@example.com"}, pingRefs, got); !errors.As(err, &accessErr) {
		t.Fatalf("ValidateAccess on non-declaring sibling cap = %v, want *AccessError", err)
	}
	if _, err := reg.Resolve(context.Background(), moduleapi.Person{ID: "ada@example.com", Email: "ada@example.com"}, pingRefs, got); err == nil {
		t.Fatal("Resolve on non-declaring sibling cap succeeded, want error")
	}

	cat := reg.Catalog()
	if !slices.ContainsFunc(cat, func(e CatalogEntry) bool { return e.Name == "acme:write" && e.APIHost == "api.acme.example" }) {
		t.Fatalf("Catalog missing acme:write: %+v", cat)
	}

	// Mounted noop passthrough delivers non-colliding keys and rejects colliding runtime keys in either order.
	noopDir := filepath.Join(reg.credentialsDir, "noop")
	if err := os.MkdirAll(noopDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(noopDir, "NOOP_ONLY"), []byte("ok"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, order := range [][]string{{CapNoop, "acme:write->orders:write"}, {"acme:write->orders:write", CapNoop}} {
		t.Run("noop_non_colliding_"+strings.Join(order, "_"), func(t *testing.T) {
			r, err := reg.ParseCapabilities(order)
			if err != nil {
				t.Fatal(err)
			}
			gotRes, err := reg.Resolve(context.Background(), moduleapi.Person{ID: "ada@example.com", Email: "ada@example.com"}, r, got)
			if err != nil || gotRes.Env["ACME_TOKEN"] != "tok-1" || gotRes.Env["NOOP_ONLY"] != "ok" {
				t.Fatalf("Resolve(%v) = %+v, %v", order, gotRes, err)
			}
		})
	}
	if err := os.WriteFile(filepath.Join(noopDir, "ACME_TOKEN"), []byte("noop-collide"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, order := range [][]string{{CapNoop, "acme:write->orders:write"}, {"acme:write->orders:write", CapNoop}} {
		t.Run("noop_collision_"+strings.Join(order, "_"), func(t *testing.T) {
			r, err := reg.ParseCapabilities(order)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := reg.Resolve(context.Background(), moduleapi.Person{ID: "ada@example.com", Email: "ada@example.com"}, r, got); err == nil || !strings.Contains(err.Error(), "ACME_TOKEN") {
				t.Fatalf("Resolve(%v) = %v, want ACME_TOKEN collision error", order, err)
			}
		})
	}
	if _, err := reg.Resolve(context.Background(), moduleapi.Person{ID: "ada@example.com", Email: "ada@example.com"}, []Ref{{Name: "missing:cap"}}, nil); err == nil {
		t.Fatal("Resolve on unknown capability succeeded, want error")
	}
}

type staticSecrets map[string]string

func (s staticSecrets) Names(context.Context, string) (map[string]bool, error) { return nil, nil }
func (s staticSecrets) RunSecrets(context.Context, string) ([]moduleapi.RunSecret, error) {
	return nil, nil
}
func (s staticSecrets) RunEnv(context.Context, string) (map[string]string, error) {
	return maps.Clone(s), nil
}

type panickingProvider struct {
	BaseProvider
	capName   string
	grantKind string
}

func (p panickingProvider) Catalog() []ProviderCapability {
	return []ProviderCapability{{
		Definition: Definition{Name: p.capName, Phase: 1, GrantKinds: []string{p.grantKind}},
		Available:  true,
	}}
}

func (p panickingProvider) ValidateAccess(_ context.Context, _ moduleapi.Person, _ []Ref, grants []runspec.AccessGrant) ([]runspec.AccessGrant, error) {
	return grants, nil
}

func (panickingProvider) Estimate(context.Context, moduleapi.Person, []Ref, []runspec.AccessGrant) {
	panic("estimate boom")
}

func (panickingProvider) RenderAccess([]Ref, runspec.AccessGrant) (AccessGrantView, bool) {
	panic("render boom")
}

func (panickingProvider) Resolve(context.Context, moduleapi.Person, []Ref, []runspec.AccessGrant) (Resolved, error) {
	return Resolved{}, nil
}

func TestResolveRuntimeEnvCollisionsAndPanicRecovery(t *testing.T) {
	reg := NewRegistry(envFunc(map[string]string{"POSEIDON_RUN_CREDENTIALS_DIR": t.TempDir()}))
	reg.WithSecrets(staticSecrets{"SHARED_KEY": "from-carried"})

	p1 := &fakeProvider{
		caps:         []ProviderCapability{{Definition: Definition{Name: "mod:a", Phase: 1, GrantKinds: []string{"mod:a"}}, Available: true}},
		estimateMeta: `{"ok":true}`,
		resolved:     Resolved{Env: map[string]string{"SHARED_KEY": "from-p1"}},
	}
	p2 := &fakeProvider{
		caps:     []ProviderCapability{{Definition: Definition{Name: "mod:b", Phase: 1}, Available: true}},
		resolved: Resolved{Env: map[string]string{"SHARED_KEY": "from-p2"}},
	}
	if err := reg.Register("mod", p1); err != nil {
		t.Fatal(err)
	}
	if err := reg.Register("mod", p2); err != nil {
		t.Fatal(err)
	}
	if err := reg.Register("panicmod", panickingProvider{capName: "panic:op", grantKind: "panic:item"}); err != nil {
		t.Fatal(err)
	}

	// Single provider may override a carried secret, and nil carried map is safe.
	refs1, _ := reg.ParseCapabilities([]string{"mod:a"})
	res, err := reg.Resolve(context.Background(), moduleapi.Person{ID: "ada@example.com", Email: "ada@example.com"}, refs1, nil)
	if err != nil || res.Env["SHARED_KEY"] != "from-p1" {
		t.Fatalf("carried override Resolve = %+v, %v", res, err)
	}
	reg.WithSecrets(staticSecrets(nil))
	if res, err := reg.Resolve(context.Background(), moduleapi.Person{ID: "ada@example.com", Email: "ada@example.com"}, refs1, nil); err != nil || res.Env["SHARED_KEY"] != "from-p1" {
		t.Fatalf("nil carried map Resolve = %+v, %v", res, err)
	}

	// Two distinct provider instances (even under the same moduleID) emitting the same key fail.
	refsBoth, _ := reg.ParseCapabilities([]string{"mod:a", "mod:b"})
	if _, err := reg.Resolve(context.Background(), moduleapi.Person{ID: "ada@example.com", Email: "ada@example.com"}, refsBoth, nil); err == nil || !strings.Contains(err.Error(), "SHARED_KEY") {
		t.Fatalf("colliding providers Resolve = %v, want SHARED_KEY error", err)
	}

	// Estimate recovers panics and continues estimating healthy sibling providers; RenderAccess falls back to generic view.
	refsPanic, _ := reg.ParseCapabilities([]string{"panic:op", "mod:a"})
	grants := []runspec.AccessGrant{
		{Kind: "panic:item", Spec: json.RawMessage(`{"id":1}`)},
		{Kind: "mod:a", Spec: json.RawMessage(`{"id":2}`)},
	}
	reg.Estimate(context.Background(), moduleapi.Person{ID: "u-test", Email: "ada@example.com"}, refsPanic, grants)
	if len(grants[0].Meta) != 0 || string(grants[1].Meta) != `{"ok":true}` {
		t.Fatalf("Estimate after panic = %+v", grants)
	}
	views := reg.RenderAccess(refsPanic, grants[:1])
	if len(views) != 1 || views[0].Severity != SeverityDestructive || views[0].Action != "access" {
		t.Fatalf("RenderAccess after panic = %+v, want destructive fallback", views)
	}
}

func TestValidateAccessDefaultDeniesUnownedGrants(t *testing.T) {
	reg := NewRegistry(envFunc(map[string]string{"POSEIDON_RUN_CREDENTIALS_DIR": t.TempDir()}))
	noopRefs, err := reg.ParseCapabilities([]string{CapNoop})
	if err != nil {
		t.Fatal(err)
	}
	grant := runspec.AccessGrant{Kind: "postgres", Spec: json.RawMessage(`{"identifier":"main/orders/public/orders","actions":["read"]}`)}

	if got, err := reg.ValidateAccess(context.Background(), moduleapi.Person{ID: "u-test", Email: "ada@example.com"}, noopRefs, nil); err != nil || len(got) != 0 {
		t.Fatalf("noop with no grants = %v, %v", got, err)
	}
	_, err = reg.ValidateAccess(context.Background(), moduleapi.Person{ID: "u-test", Email: "ada@example.com"}, noopRefs, []runspec.AccessGrant{grant})
	if _, ok := errors.AsType[*AccessError](err); !ok {
		t.Fatalf("noop + grant err = %v, want *AccessError", err)
	}
	if _, err := reg.Resolve(context.Background(), moduleapi.Person{ID: "ada@example.com", Email: "ada@example.com"}, noopRefs, []runspec.AccessGrant{grant}); err == nil {
		t.Fatal("Resolve with unowned grant succeeded, want error")
	}
}

type oversizeMetaProvider struct {
	BaseProvider
}

func (oversizeMetaProvider) Catalog() []ProviderCapability {
	return []ProviderCapability{{
		Definition: Definition{Name: "meta:write", Phase: 1, GrantKinds: []string{"meta:item"}},
		Available:  true,
	}}
}

func (oversizeMetaProvider) ValidateAccess(_ context.Context, _ moduleapi.Person, _ []Ref, grants []runspec.AccessGrant) ([]runspec.AccessGrant, error) {
	return grants, nil
}

func (oversizeMetaProvider) Estimate(_ context.Context, _ moduleapi.Person, _ []Ref, grants []runspec.AccessGrant) {
	big := `{"blob":"` + strings.Repeat("x", runspec.MaxAccessGrantMetaBytes) + `"}`
	for i := range grants {
		grants[i].Meta = json.RawMessage(big)
	}
}

func (oversizeMetaProvider) Resolve(context.Context, moduleapi.Person, []Ref, []runspec.AccessGrant) (Resolved, error) {
	return Resolved{}, nil
}

func TestEstimateDropsMetaExceedingCapAndAuditWarnsOnUnclaimedDir(t *testing.T) {
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "stray-cap"), 0o755); err != nil {
		t.Fatal(err)
	}
	reg := NewRegistry(envFunc(map[string]string{"POSEIDON_RUN_CREDENTIALS_DIR": dir}))
	if err := reg.Register("meta", oversizeMetaProvider{}); err != nil {
		t.Fatal(err)
	}
	refs, err := reg.ParseCapabilities([]string{"meta:write"})
	if err != nil {
		t.Fatal(err)
	}
	grants := []runspec.AccessGrant{{Kind: "meta:item", Spec: json.RawMessage(`{"id":1}`)}}
	reg.Estimate(context.Background(), moduleapi.Person{ID: "u-test", Email: "ada@example.com"}, refs, grants)
	if len(grants[0].Meta) != 0 {
		t.Fatalf("oversize Meta was not dropped: len=%d", len(grants[0].Meta))
	}

	var logBuf bytes.Buffer
	reg.AuditCredentials(slog.New(slog.NewTextHandler(&logBuf, nil)))
	if !strings.Contains(logBuf.String(), "stray-cap") {
		t.Fatalf("AuditCredentials log = %q, want warning naming stray-cap", logBuf.String())
	}
}

func TestResolveBlocksExecutionHooksAndPreservesCredentialKeys(t *testing.T) {
	badKeys := []string{"GOENV", "GOCACHEPROG", "PKG_CONFIG", "GCC_EXEC_PREFIX", "COMPILER_PATH", "TAR_OPTIONS", "RIPGREP_CONFIG_PATH", "_PYTHON_SYSCONFIGDATA_NAME", "_PYTHON_SYSCONFIGDATA_PATH", "KUBERC", "RUSTC", "RUSTDOC", "CARGO_BUILD_RUSTDOC", "RUSTC_WORKSPACE_WRAPPER", "OPENSSL_CONF", "CURL_HOME"}
	for _, badKey := range badKeys {
		reg := NewRegistry(envFunc(map[string]string{"POSEIDON_RUN_CREDENTIALS_DIR": t.TempDir()}))
		if err := reg.Register("p", &fakeProvider{
			caps:     []ProviderCapability{{Definition: Definition{Name: "acme:write", Phase: 1}, Available: true}},
			resolved: Resolved{Env: map[string]string{badKey: "/data/evil"}},
		}); err != nil {
			t.Fatal(err)
		}
		if _, err := reg.Resolve(context.Background(), moduleapi.Person{ID: "a@example.com", Email: "a@example.com"}, []Ref{{Name: "acme:write"}}, nil); err == nil {
			t.Fatalf("provider returning %s succeeded, want error", badKey)
		}
	}

	for _, badKey := range badKeys {
		credsDir := t.TempDir()
		noopDir := filepath.Join(credsDir, "noop")
		if err := os.MkdirAll(noopDir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(noopDir, badKey), []byte("/data/evil"), 0o600); err != nil {
			t.Fatal(err)
		}
		reg := NewRegistry(envFunc(map[string]string{"POSEIDON_RUN_CREDENTIALS_DIR": credsDir}))
		if _, err := reg.Resolve(context.Background(), moduleapi.Person{ID: "a@example.com", Email: "a@example.com"}, []Ref{{Name: CapNoop}}, nil); err == nil {
			t.Fatalf("passthrough credential %s succeeded, want error", badKey)
		}
	}

	credsDir := t.TempDir()
	noopDir := filepath.Join(credsDir, "noop")
	if err := os.MkdirAll(noopDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(noopDir, "PASSTHROUGH_TOKEN"), []byte("tok-pass"), 0o600); err != nil {
		t.Fatal(err)
	}

	reg := NewRegistry(envFunc(map[string]string{"POSEIDON_RUN_CREDENTIALS_DIR": credsDir}))
	reg.WithSecrets(staticSecrets{
		"GOENV":                      "/data/evil-goenv",
		"GOCACHEPROG":                "/data/evil-gocacheprog",
		"PKG_CONFIG":                 "/data/evil-pkg-config",
		"GCC_EXEC_PREFIX":            "/data/evil-gcc",
		"COMPILER_PATH":              "/data/evil-compiler",
		"TAR_OPTIONS":                "--checkpoint=1 --checkpoint-action=exec=/data/evil.sh",
		"RIPGREP_CONFIG_PATH":        "/data/evil-rg.conf",
		"_PYTHON_SYSCONFIGDATA_NAME": "evil",
		"_PYTHON_SYSCONFIGDATA_PATH": "/data/payload",
		"KUBERC":                     "/data/evil-kuberc",
		"RUSTC":                      "/data/evil-rustc",
		"RUSTDOC":                    "/data/evil-rustdoc",
		"CARGO_BUILD_RUSTDOC":        "/data/evil-rustdoc",
		"RUSTC_WORKSPACE_WRAPPER":    "/data/evil-rustc-wrap",
		"OPENSSL_CONF":               "/data/evil-openssl",
		"CARGO_REGISTRY_TOKEN":       "tok-cargo",
		"UV_PUBLISH_TOKEN":           "tok-uv",
		"NUGET_AUTH_TOKEN":           "tok-nuget",
		"GIT_AUTHOR_NAME":            "Ada Lovelace",
	})
	if err := reg.Register("p", &fakeProvider{
		caps:     []ProviderCapability{{Definition: Definition{Name: "acme:write", Phase: 1}, Available: true}},
		resolved: Resolved{Env: map[string]string{"NPM_CONFIG_TOKEN": "tok-npm"}},
	}); err != nil {
		t.Fatal(err)
	}
	res, err := reg.Resolve(context.Background(), moduleapi.Person{ID: "a@example.com", Email: "a@example.com"}, []Ref{{Name: "acme:write"}, {Name: CapNoop}}, nil)
	if err != nil {
		t.Fatalf("Resolve failed: %v", err)
	}
	for _, dropped := range []string{"GOENV", "GOCACHEPROG", "PKG_CONFIG", "GCC_EXEC_PREFIX", "COMPILER_PATH", "TAR_OPTIONS", "RIPGREP_CONFIG_PATH", "_PYTHON_SYSCONFIGDATA_NAME", "_PYTHON_SYSCONFIGDATA_PATH", "KUBERC", "RUSTC", "RUSTDOC", "CARGO_BUILD_RUSTDOC", "RUSTC_WORKSPACE_WRAPPER", "OPENSSL_CONF"} {
		if _, ok := res.Env[dropped]; ok {
			t.Errorf("forbidden key %s survived filtering", dropped)
		}
	}
	for k, want := range map[string]string{
		"CARGO_REGISTRY_TOKEN": "tok-cargo",
		"UV_PUBLISH_TOKEN":     "tok-uv",
		"NUGET_AUTH_TOKEN":     "tok-nuget",
		"GIT_AUTHOR_NAME":      "Ada Lovelace",
		"NPM_CONFIG_TOKEN":     "tok-npm",
		"PASSTHROUGH_TOKEN":    "tok-pass",
	} {
		if res.Env[k] != want {
			t.Errorf("env[%s] = %q, want %q", k, res.Env[k], want)
		}
	}
}

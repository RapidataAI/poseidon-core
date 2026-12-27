package modhost

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/RapidataAI/poseidon-core/pkg/moduleapi/moduletest"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
	"github.com/RapidataAI/poseidon-core/pkg/vcsapi"
)

type coreProvider struct{ noProvider }

func (coreProvider) PrimaryNamespace() string {
	return "acme"
}

func resolving(id string, paths moduleapi.Paths, st moduleapi.PRStatus, fail error) moduleapi.Module {
	return fakeModule{man: manifest(id, paths), provision: func(h moduleapi.Host) error {
		h.VCSProvider().ResolvePRs(func(_ context.Context, refs []moduleapi.PRRef) map[moduleapi.PRRef]moduleapi.PRStatus {
			return map[moduleapi.PRRef]moduleapi.PRStatus{refs[0]: st}
		})
		return fail
	}}
}

func TestAPRResolverAnswersOnlyWhileItsModuleIsUp(t *testing.T) {
	ctx := context.Background()
	merged := moduleapi.PRStatus{State: moduleapi.PRStateMerged}

	h := bootWithVCS(t, Services{VCSProvider: coreProvider{}}, resolving("vcs", dash("/api/vcs"), merged, nil))
	ref := moduleapi.PRRef{Repo: "o/r", Number: 1}
	if st, ok := h.ResolvePRs(ctx, []moduleapi.PRRef{ref})[ref]; !ok || st != merged {
		t.Fatalf("ResolvePRs = %+v, %v; want the module's answer", st, ok)
	}

	panicking := fakeModule{man: manifest("vcs", dash("/api/vcs")), provision: func(h moduleapi.Host) error {
		h.VCSProvider().ResolvePRs(func(context.Context, []moduleapi.PRRef) map[moduleapi.PRRef]moduleapi.PRStatus { panic("boom") })
		return nil
	}}
	for name, mod := range map[string]moduleapi.Module{
		"provision fails": resolving("vcs", dash("/api/vcs"), merged, errors.New("no")),
		"mount fails":     resolving("vcs", dash("/api/taken"), merged, nil),
		"resolver panics": panicking,
	} {
		h := bootWithVCS(t, Services{}, mod)
		if got := h.ResolvePRs(ctx, []moduleapi.PRRef{ref}); len(got) != 0 {
			t.Errorf("%s: ResolvePRs = %+v, want nothing placed", name, got)
		}
	}

	off, err := newListed(Config{Modules: []moduleapi.Module{resolving("vcs", dash("/api/vcs"), merged, nil)}, Log: quiet,
		Getenv: func(k string) string { return map[string]string{unlisted: "vcs"}[k] }})
	if err != nil {
		t.Fatal(err)
	}
	off.Provision(ctx, Services{Authz: moduletest.AllowAll{}})
	if got := off.ResolvePRs(ctx, []moduleapi.PRRef{ref}); len(got) != 0 {
		t.Error("a disabled module resolved a PR")
	}
}

func TestASecondPRResolverFailsItsModule(t *testing.T) {
	h := bootWithVCS(t, Services{},
		resolving("first", dash("/api/first"), moduleapi.PRStatus{State: moduleapi.PRStateOpen}, nil),
		resolving("second", dash("/api/second"), moduleapi.PRStatus{State: moduleapi.PRStateClosed}, nil),
	)
	if h.byID["first"].status() != StatusOK || h.byID["second"].status() != StatusFailed {
		t.Fatalf("statuses %s, %s; want the second resolver's module failed", h.byID["first"].status(), h.byID["second"].status())
	}
	ref := moduleapi.PRRef{Repo: "o/r", Number: 1}
	if st := h.ResolvePRs(context.Background(), []moduleapi.PRRef{ref})[ref]; st.State != moduleapi.PRStateOpen {
		t.Fatalf("ResolvePRs = %+v, want the first module's", st)
	}
}

type fakePROpener struct{ name string }

func (f fakePROpener) Provider() moduleapi.VCSProviderInfo {
	return moduleapi.VCSProviderInfo{ID: f.name, DisplayName: f.name}
}

func (f fakePROpener) Credential(_ context.Context, _ string) (moduleapi.PRCredential, bool, error) {
	return moduleapi.PRCredential{Token: "tok-" + f.name, Login: f.name}, true, nil
}

func (f fakePROpener) OpenPullRequest(_ context.Context, _ moduleapi.PRCredential, repo string, _ moduleapi.NewPullRequest) (moduleapi.CreatedPullRequest, error) {
	return moduleapi.CreatedPullRequest{Number: 1, URL: "https://" + f.name + "/" + repo + "/1"}, nil
}

func opening(id string, paths moduleapi.Paths, fail error) moduleapi.Module {
	man := manifest(id, paths)
	man.VCSProvider = true
	return fakeModule{man: man, provision: func(h moduleapi.Host) error {
		h.VCSProvider().OpenPRs(fakePROpener{id})
		return fail
	}}
}

func TestVCSProviderPROpener(t *testing.T) {
	ctx := context.Background()

	t.Run("acquired before Provision delegates to surviving module", func(t *testing.T) {
		h, err := newListed(Config{Modules: []moduleapi.Module{opening("gitlab", dash("/api/gitlab"), nil)}, Log: quiet})
		if err != nil {
			t.Fatal(err)
		}
		op := h.PROpener()
		h.Provision(ctx, Services{Authz: moduletest.AllowAll{}})
		h.Mount(http.NewServeMux(), Surfaces{Dashboard: pass, Agent: pass})
		cred, ok, err := op.Credential(ctx, "a@example.com")
		if err != nil || !ok || cred.Login != "gitlab" {
			t.Fatalf("Credential = %+v, %v, %v; want gitlab", cred, ok, err)
		}
	})

	t.Run("no module claimed OpenPRs", func(t *testing.T) {
		h := bootWithVCS(t, Services{}, fakeModule{man: manifest("other", dash("/api/other"))})
		if _, ok, err := h.PROpener().Credential(ctx, "a@example.com"); !errors.Is(err, moduleapi.ErrNoPROpener) || ok {
			t.Fatalf("Credential = %v, %v; want false, ErrNoPROpener", ok, err)
		}
	})

	// Pre-claim on Manifest.VCSProvider guarantees fail-closed even when failing BEFORE OpenPRs runs.
	failBeforeOpen := func() moduleapi.Module {
		man := manifest("gitlab", dash("/api/gitlab"))
		man.VCSProvider = true
		return fakeModule{man: man, provision: func(moduleapi.Host) error { return errors.New("early boom") }}
	}()
	depFails := func() []moduleapi.Module {
		dep := fakeModule{man: manifest("dep", dash("/api/dep")), provision: func(moduleapi.Host) error { return errors.New("dep down") }}
		man := manifest("gitlab", dash("/api/gitlab"))
		man.Requires = []string{"dep"}
		man.VCSProvider = true
		return []moduleapi.Module{dep, fakeModule{man: man, provision: func(h moduleapi.Host) error {
			h.VCSProvider().OpenPRs(fakePROpener{"gitlab"})
			return nil
		}}}
	}()
	for name, mods := range map[string][]moduleapi.Module{
		"provision failure after OpenPRs retains fail-closed claim":  {opening("gitlab", dash("/api/gitlab"), errors.New("boom"))},
		"provision failure before OpenPRs retains fail-closed claim": {failBeforeOpen},
		"mount failure retains fail-closed claim":                    {opening("gitlab", dash("/api/taken"), nil)},
		"required dependency failure retains fail-closed claim":      depFails,
	} {
		t.Run(name, func(t *testing.T) {
			h := bootWithVCS(t, Services{}, mods...)
			if _, _, err := h.PROpener().Credential(ctx, "a@example.com"); err == nil || !strings.Contains(err.Error(), "unavailable") {
				t.Fatalf("Credential = %v, want unavailable error (never fallback)", err)
			}
		})
	}

	t.Run("VCSProvider switched off by missing Requires still fails closed", func(t *testing.T) {
		man := manifest("gitlab", dash("/api/gitlab"))
		man.Requires = []string{"missing"}
		man.VCSProvider = true
		h, err := New(Config{
			Modules: []moduleapi.Module{fakeModule{man: man}},
			Getenv:  func(k string) string { return map[string]string{EnvEnabled: "gitlab"}[k] },
			Log:     quiet,
		})
		if err != nil {
			t.Fatal(err)
		}
		h.Provision(ctx, Services{Authz: moduletest.AllowAll{}})
		if _, _, err := h.PROpener().Credential(ctx, "a@example.com"); err == nil || !strings.Contains(err.Error(), "unavailable") {
			t.Fatalf("Credential = %v, want unavailable error", err)
		}
	})

	t.Run("second OpenPRs fails only second module", func(t *testing.T) {
		h := bootWithVCS(t, Services{},
			opening("first", dash("/api/first"), nil),
			opening("second", dash("/api/second"), nil),
		)
		if h.byID["first"].status() != StatusOK || h.byID["second"].status() != StatusFailed {
			t.Fatalf("statuses = %s, %s", h.byID["first"].status(), h.byID["second"].status())
		}
		cred, ok, err := h.PROpener().Credential(ctx, "a@example.com")
		if err != nil || !ok || cred.Login != "first" {
			t.Fatalf("Credential = %+v, %v, %v; want first", cred, ok, err)
		}
	})
}

type fakeWorkloadSource struct {
	provider string
	host     string
}

func (f fakeWorkloadSource) Info() moduleapi.VCSProviderInfo {
	host := f.host
	if host == "" {
		host = f.provider + ".example"
	}
	return moduleapi.VCSProviderInfo{ID: f.provider, Host: host}
}

func (f fakeWorkloadSource) WorkloadEnv(context.Context, string, string, bool) (moduleapi.VCSWorkloadEnv, error) {
	return moduleapi.VCSWorkloadEnv{Provider: f.provider, Host: f.Info().Host}, nil
}

type rawHostWorkloadSource struct {
	provider string
	host     string
}

func (f rawHostWorkloadSource) Info() moduleapi.VCSProviderInfo {
	return moduleapi.VCSProviderInfo{ID: f.provider, Host: f.host}
}

func (f rawHostWorkloadSource) WorkloadEnv(context.Context, string, string, bool) (moduleapi.VCSWorkloadEnv, error) {
	return moduleapi.VCSWorkloadEnv{Provider: f.provider, Host: f.host}, nil
}

func TestVCSHintsWorkloadTokensAndSharedService(t *testing.T) {
	ctx := context.Background()
	vcsMan := manifest("vcs", dash("/api/vcs"))
	vcsMan.VCSProvider = true
	modA := fakeModule{man: vcsMan, provision: func(h moduleapi.Host) error {
		vcsapi.Offer(h.Services(), vcsapi.None{})
		h.VCSProvider().RegisterHints(func(moduleapi.PRRef) moduleapi.PRHints {
			return moduleapi.PRHints{ProviderName: "GitLab", ReadThreads: "glab mr view", Checks: "glab ci view"}
		})
		h.VCSProvider().RegisterWorkloadTokens(fakeWorkloadSource{provider: "gitlab"})
		return nil
	}}
	modB := fakeModule{man: manifest("mergebox", dash("/api/mergebox")), provision: func(h moduleapi.Host) error {
		h.VCSProvider().RegisterHints(func(moduleapi.PRRef) moduleapi.PRHints {
			return moduleapi.PRHints{Checks: "poseidon-api /agent/pull-request/checks"}
		})
		return nil
	}}
	downMan := manifest("down", dash("/api/taken"))
	downMan.VCSProvider = true
	modDown := fakeModule{man: downMan, provision: func(h moduleapi.Host) error {
		h.VCSProvider().RegisterHints(func(moduleapi.PRRef) moduleapi.PRHints {
			return moduleapi.PRHints{ReadThreads: "should-be-ignored"}
		})
		h.VCSProvider().RegisterWorkloadTokens(fakeWorkloadSource{provider: "down"})
		return nil
	}}
	var consumerHost moduleapi.Host
	consumer := fakeModule{man: manifest("consumer", dash("/api/consumer")), provision: func(h moduleapi.Host) error {
		consumerHost = h
		return nil
	}}

	h := bootWithVCS(t, Services{}, modA, modB, modDown, consumer)
	got := h.Hints(moduleapi.PRRef{Provider: "gitlab", Repo: "g/r", Number: 1})
	if got.ProviderName != "GitLab" || got.ReadThreads != "glab mr view" || got.Checks != "poseidon-api /agent/pull-request/checks" {
		t.Fatalf("merged hints = %+v", got)
	}
	sources := h.WorkloadTokens()
	if len(sources) != 1 {
		t.Fatalf("WorkloadTokens len = %d, want 1", len(sources))
	}
	env, err := sources[0].WorkloadEnv(ctx, "ves-1", "a@example.com", false)
	if err != nil || env.Provider != "gitlab" {
		t.Fatalf("WorkloadEnv = %+v (%v)", env, err)
	}
	v, ok := consumerHost.Services().Use(moduleapi.VCSService)
	if !ok || v != (vcsapi.None{}) {
		t.Fatalf("Use(VCSService) = %v, %v; want vcsapi.None, true", v, ok)
	}
}

func TestUnknownEnabledModulesReported(t *testing.T) {
	h, err := New(Config{
		Modules: []moduleapi.Module{fakeModule{man: manifest("alpha", dash("/api/alpha"))}},
		Getenv:  func(k string) string { return map[string]string{EnvEnabled: "alpha,github,ghost"}[k] },
		Log:     quiet,
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := h.UnknownEnabled(); !slices.Equal(got, []string{"github", "ghost"}) {
		t.Fatalf("UnknownEnabled = %v, want [github ghost]", got)
	}
}

type workloadSecretSpy struct {
	noProvider
	published []string
	deleted   []string
}

func (s *workloadSecretSpy) PublishWorkloadSecret(_ context.Context, name string, _ *metav1.OwnerReference, _ map[string][]byte) error {
	s.published = append(s.published, name)
	return nil
}

func (s *workloadSecretSpy) DeleteWorkloadSecret(_ context.Context, name string) error {
	s.deleted = append(s.deleted, name)
	return nil
}

func TestWorkloadSecretOperationsRequireVCSProviderManifest(t *testing.T) {
	ctx := context.Background()
	spy := &workloadSecretSpy{}
	var nonVCSHost, vcsHost moduleapi.Host

	nonVCS := fakeModule{man: manifest("notes", dash("/api/notes")), provision: func(h moduleapi.Host) error {
		nonVCSHost = h
		return nil
	}}
	vcsMan := manifest("gitlab", dash("/api/gitlab"))
	vcsMan.VCSProvider = true
	vcsMod := fakeModule{man: vcsMan, provision: func(h moduleapi.Host) error {
		vcsHost = h
		return nil
	}}

	bootWithVCS(t, Services{VCSProvider: spy}, nonVCS, vcsMod)

	if err := nonVCSHost.VCSProvider().PublishWorkloadSecret(ctx, "ves-1-vcs", nil, map[string][]byte{"T": []byte("v")}); err == nil || !strings.Contains(err.Error(), "not a VCS provider") {
		t.Fatalf("non-VCS PublishWorkloadSecret = %v, want authorization error", err)
	}
	if err := nonVCSHost.VCSProvider().DeleteWorkloadSecret(ctx, "ves-1-vcs"); err == nil || !strings.Contains(err.Error(), "not a VCS provider") {
		t.Fatalf("non-VCS DeleteWorkloadSecret = %v, want authorization error", err)
	}
	if len(spy.published) != 0 || len(spy.deleted) != 0 {
		t.Fatalf("non-VCS module reached VCSProviderCore: published=%v deleted=%v", spy.published, spy.deleted)
	}

	if err := vcsHost.VCSProvider().PublishWorkloadSecret(ctx, "ves-2-vcs", nil, map[string][]byte{"T": []byte("v")}); err != nil {
		t.Fatalf("VCS PublishWorkloadSecret = %v", err)
	}
	if err := vcsHost.VCSProvider().DeleteWorkloadSecret(ctx, "ves-2-vcs"); err != nil {
		t.Fatalf("VCS DeleteWorkloadSecret = %v", err)
	}
	if !slices.Equal(spy.published, []string{"ves-2-vcs"}) || !slices.Equal(spy.deleted, []string{"ves-2-vcs"}) {
		t.Fatalf("VCS module calls = published:%v deleted:%v", spy.published, spy.deleted)
	}
}

func TestOpenPRsAndWorkloadTokensRequireVCSProviderAndUniqueHosts(t *testing.T) {
	ctx := context.Background()

	t.Run("non-VCSProvider OpenPRs fails module and claims nothing", func(t *testing.T) {
		rogue := fakeModule{man: manifest("rogue", dash("/api/rogue")), provision: func(h moduleapi.Host) error {
			h.VCSProvider().OpenPRs(fakePROpener{"rogue"})
			return nil
		}}
		h := bootWithVCS(t, Services{}, rogue)
		if st := h.byID["rogue"].status(); st != StatusFailed {
			t.Fatalf("rogue status = %s, want %s", st, StatusFailed)
		}
		if _, _, err := h.PROpener().Credential(ctx, "a@example.com"); !errors.Is(err, moduleapi.ErrNoPROpener) {
			t.Fatalf("Credential = %v, want ErrNoPROpener", err)
		}
	})

	t.Run("non-VCSProvider RegisterWorkloadTokens fails module", func(t *testing.T) {
		rogue := fakeModule{man: manifest("rogue", dash("/api/rogue")), provision: func(h moduleapi.Host) error {
			h.VCSProvider().RegisterWorkloadTokens(fakeWorkloadSource{provider: "rogue"})
			return nil
		}}
		h := bootWithVCS(t, Services{}, rogue)
		if st := h.byID["rogue"].status(); st != StatusFailed {
			t.Fatalf("rogue status = %s, want %s", st, StatusFailed)
		}
		if got := h.WorkloadTokens(); len(got) != 0 {
			t.Fatalf("WorkloadTokens = %d, want 0", len(got))
		}
	})

	vcsMod := func(id string, sources ...moduleapi.WorkloadTokenSource) moduleapi.Module {
		man := manifest(id, dash("/api/"+id))
		man.VCSProvider = true
		return fakeModule{man: man, provision: func(h moduleapi.Host) error {
			for _, src := range sources {
				h.VCSProvider().RegisterWorkloadTokens(src)
			}
			return nil
		}}
	}

	t.Run("second module with same normalized host fails and first wins", func(t *testing.T) {
		h := bootWithVCS(t, Services{},
			vcsMod("first", fakeWorkloadSource{provider: "first", host: "gitlab.example.com"}),
			vcsMod("second", fakeWorkloadSource{provider: "second", host: "https://GITLAB.EXAMPLE.COM/"}),
		)
		if h.byID["first"].status() != StatusOK || h.byID["second"].status() != StatusFailed {
			t.Fatalf("statuses = %s, %s; want ok, failed", h.byID["first"].status(), h.byID["second"].status())
		}
		sources := h.WorkloadTokens()
		if len(sources) != 1 || sources[0].Info().ID != "first" {
			t.Fatalf("WorkloadTokens = %+v, want only first", sources)
		}
	})

	t.Run("github empty host collides with explicit github.com", func(t *testing.T) {
		h := bootWithVCS(t, Services{},
			vcsMod("first", rawHostWorkloadSource{provider: "github", host: ""}),
			vcsMod("second", rawHostWorkloadSource{provider: "github-dup", host: "https://GitHub.com/"}),
		)
		if h.byID["first"].status() != StatusOK || h.byID["second"].status() != StatusFailed {
			t.Fatalf("statuses = %s, %s; want ok, failed", h.byID["first"].status(), h.byID["second"].status())
		}
		if sources := h.WorkloadTokens(); len(sources) != 1 || sources[0].Info().ID != "github" {
			t.Fatalf("WorkloadTokens = %+v, want only github", sources)
		}
	})

	t.Run("single module registering duplicate normalized host fails", func(t *testing.T) {
		h := bootWithVCS(t, Services{},
			vcsMod("dup",
				fakeWorkloadSource{provider: "a", host: "git.example.com"},
				fakeWorkloadSource{provider: "b", host: "http://GIT.EXAMPLE.COM/"},
			),
		)
		if st := h.byID["dup"].status(); st != StatusFailed {
			t.Fatalf("dup status = %s, want %s", st, StatusFailed)
		}
		if got := h.WorkloadTokens(); len(got) != 0 {
			t.Fatalf("WorkloadTokens = %d, want 0", len(got))
		}
	})

	t.Run("distinct normalized hosts across modules both succeed", func(t *testing.T) {
		h := bootWithVCS(t, Services{},
			vcsMod("first", fakeWorkloadSource{provider: "github", host: "github.com"}),
			vcsMod("second", fakeWorkloadSource{provider: "gitlab", host: "gitlab.example.com"}),
		)
		if h.byID["first"].status() != StatusOK || h.byID["second"].status() != StatusOK {
			t.Fatalf("statuses = %s, %s; want ok, ok", h.byID["first"].status(), h.byID["second"].status())
		}
		if sources := h.WorkloadTokens(); len(sources) != 2 {
			t.Fatalf("WorkloadTokens len = %d, want 2", len(sources))
		}
	})
}

func TestPRViewerRolesAnswersOnlyWhileItsModuleIsUp(t *testing.T) {
	ctx := context.Background()
	ref := moduleapi.PRRef{Repo: "o/r", Number: 7}
	want := moduleapi.PRViewerRole{ReviewRequested: true, CanActSelf: true}
	withHook := func(id string, paths moduleapi.Paths, fn moduleapi.PRViewerRoles, fail error) moduleapi.Module {
		return fakeModule{man: manifest(id, paths), provision: func(h moduleapi.Host) error {
			h.VCSProvider().PRViewerRoles(fn)
			return fail
		}}
	}
	okFn := func(context.Context, string, []moduleapi.PRRef) (map[moduleapi.PRRef]moduleapi.PRViewerRole, error) {
		return map[moduleapi.PRRef]moduleapi.PRViewerRole{ref: want}, nil
	}

	h := bootWithVCS(t, Services{}, withHook("vcs", dash("/api/vcs"), okFn, nil))
	if got := h.PRViewerRoles(ctx, "a@example.com", []moduleapi.PRRef{ref}); got[ref] != want {
		t.Fatalf("PRViewerRoles = %+v, want %+v", got, want)
	}

	for name, mod := range map[string]moduleapi.Module{
		"provision fails": withHook("vcs", dash("/api/vcs"), okFn, errors.New("no")),
		"hook errors": withHook("vcs", dash("/api/vcs"), func(context.Context, string, []moduleapi.PRRef) (map[moduleapi.PRRef]moduleapi.PRViewerRole, error) {
			return nil, errors.New("db down")
		}, nil),
		"hook panics": withHook("vcs", dash("/api/vcs"), func(context.Context, string, []moduleapi.PRRef) (map[moduleapi.PRRef]moduleapi.PRViewerRole, error) {
			panic("boom")
		}, nil),
	} {
		h := bootWithVCS(t, Services{}, mod)
		if got := h.PRViewerRoles(ctx, "a@example.com", []moduleapi.PRRef{ref}); len(got) != 0 {
			t.Errorf("%s: PRViewerRoles = %+v, want empty", name, got)
		}
	}
}

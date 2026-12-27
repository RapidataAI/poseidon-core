package modhost

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/RapidataAI/poseidon-core/gateway/internal/agents"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
)

// A module's credential keys may not cover another module's: notes' "notes-" would reach notes-archive's.
func TestPersonCredentialsRefusesAPrefixCoveringAnotherModule(t *testing.T) {
	asks := func(id string) fakeModule {
		return fakeModule{man: manifest(id, dash("/api/"+id)), provision: func(h moduleapi.Host) error {
			h.PersonCredentials()
			return nil
		}}
	}
	h, _, _ := boot(t, nil, asks("notes"), asks("notes-archive"))
	for id, want := range map[string]Status{"notes": StatusFailed, "notes-archive": StatusOK} {
		if st := h.byID[id].status(); st != want {
			t.Errorf("%s = %s, want %s", id, st, want)
		}
	}
}

func TestPersonCredentialsPassesManifestLegacyKeys(t *testing.T) {
	var gotPrefix string
	var gotLegacy []string
	man := manifest("vcs", dash("/api/vcs"))
	man.LegacyCredentialKeys = []string{"GITHUB_TOKEN"}
	mod := fakeModule{man: man, provision: func(h moduleapi.Host) error {
		h.PersonCredentials()
		return nil
	}}
	bootWithVCS(t, Services{
		PersonCredentials: func(prefix string, legacyKeys ...string) moduleapi.PersonCredentials {
			gotPrefix = prefix
			gotLegacy = slices.Clone(legacyKeys)
			return noPersonCredentials{}
		},
	}, mod)
	if gotPrefix != "vcs-" || !slices.Equal(gotLegacy, []string{"GITHUB_TOKEN"}) {
		t.Fatalf("PersonCredentials called with prefix=%q legacy=%v; want vcs-, [GITHUB_TOKEN]", gotPrefix, gotLegacy)
	}
}

func TestNewRejectsDuplicateLegacyCredentialKeysAcrossModules(t *testing.T) {
	withLegacy := func(id string, keys ...string) moduleapi.Module {
		man := manifest(id, dash("/api/"+id))
		man.LegacyCredentialKeys = keys
		return fakeModule{man: man}
	}

	_, err := New(Config{
		Modules: []moduleapi.Module{
			withLegacy("alpha", "GITHUB_TOKEN", "GITHUB_LOGIN"),
			withLegacy("beta", "GITHUB_LOGIN"),
		},
		Getenv: func(k string) string { return map[string]string{EnvEnabled: "alpha"}[k] },
		Log:    quiet,
	})
	if err == nil || !strings.Contains(err.Error(), "GITHUB_LOGIN") {
		t.Fatalf("duplicate LegacyCredentialKeys across modules = %v, want error naming GITHUB_LOGIN", err)
	}

	if _, err := New(Config{
		Modules: []moduleapi.Module{
			withLegacy("alpha", "GITHUB_TOKEN"),
			withLegacy("beta", "GITLAB_TOKEN"),
		},
		Log: quiet,
	}); err != nil {
		t.Fatalf("disjoint LegacyCredentialKeys = %v, want nil", err)
	}
}

// A switched-off module's credential kind stays declared, so a stored key keeps its status and can be removed.
func TestCredentialKindsOutliveTheirModuleSwitch(t *testing.T) {
	off := manifest("keys", dash("/api/keys"))
	off.CredentialKinds = []moduleapi.CredentialKind{{Kind: "keys", EnvKey: "KEYS_API_KEY", StatusKey: "hasKeys"}}
	h, err := newListed(Config{Modules: []moduleapi.Module{fakeModule{man: off}}, Log: quiet,
		Getenv: env(map[string]string{unlisted: "keys"})})
	if err != nil {
		t.Fatal(err)
	}
	if got := h.CredentialKinds(); len(got) != 1 || got[0].StatusKey != "hasKeys" {
		t.Fatalf("CredentialKinds with the module off = %+v, want its kind", got)
	}
	h.Provision(context.Background(), Services{})
	if !agents.ReservedEnv("keys_api_key") {
		t.Error("a secret layer may set KEYS_API_KEY, which the keys kind mounts")
	}
}

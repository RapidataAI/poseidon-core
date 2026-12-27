package agents

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"

	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
)

var quiet = slog.New(slog.NewTextHandler(io.Discard, nil))

// acme is a module that brings a harness, a provider and a model family, all billed on one key.
var acme = moduleapi.AgentIDs{Providers: []string{"acme"}, Harnesses: []string{"acme-cli"}, ModelPrefixes: []string{"acme/"}}

func acmeKeys(sel moduleapi.AgentSelection, via moduleapi.SpawnVia) []moduleapi.AgentKey {
	return []moduleapi.AgentKey{{Kind: "acme", Label: "Acme", Missing: &moduleapi.SpawnError{
		Status: http.StatusPreconditionRequired, Code: "needs_acme_key", Message: string(via) + " " + sel.Model}}}
}

func withAcme(t *testing.T, state *State) *Registry {
	t.Helper()
	r := New()
	r.Log = quiet
	if err := r.Declare("acme", acme, func() State { return *state }); err != nil {
		t.Fatal(err)
	}
	if err := r.AddKeys("acme", acmeKeys); err != nil {
		t.Fatal(err)
	}
	return r
}

// Without modules core serves no harness, on a fresh registry and a nil one alike.
func TestCheckWithoutModules(t *testing.T) {
	for _, r := range []*Registry{New(), nil} {
		for _, sel := range []moduleapi.AgentSelection{{}, {Provider: moduleapi.NativeProvider}, {Model: "some-new-model"}} {
			if se := r.Check(sel); se != nil {
				t.Errorf("nil=%v: Check(%+v) = %v, want nil", r == nil, sel, se)
			}
		}
		for sel, code := range map[moduleapi.AgentSelection]string{
			{Provider: "beta"}: "invalid_provider", {Harness: "beta"}: "invalid_harness", {Harness: "Beta"}: "invalid_harness",
			{Harness: "acme-cli"}: "invalid_harness", // a custom id no module claims
			{Provider: moduleapi.NativeProvider, Harness: "pane"}: "invalid_harness",
		} {
			if se := r.Check(sel); se == nil || se.Status != http.StatusBadRequest || se.Code != code {
				t.Errorf("nil=%v: Check(%+v) = %+v, want 400 %s", r == nil, sel, se, code)
			}
		}
		if keys := r.Keys(moduleapi.AgentSelection{Harness: "beta"}, moduleapi.ViaSpawner); len(keys) != 0 {
			t.Errorf("nil=%v: Keys(beta) = %+v, want none", r == nil, keys)
		}
		if hs := r.ServingHarnesses(); len(hs) != 0 {
			t.Errorf("nil=%v: ServingHarnesses = %v, want none", r == nil, hs)
		}
	}
}

// A switched-off module's ids are refused by its id, a failed one's as unavailable, and a
// serving one's pass.
func TestCheckFollowsTheModulesState(t *testing.T) {
	state := Disabled
	r := withAcme(t, &state)
	for _, sel := range []moduleapi.AgentSelection{{Provider: "acme"}, {Harness: "acme-cli"}, {Model: "acme/big"}} {
		state = Disabled
		se := r.Check(sel)
		if se == nil || se.Status != http.StatusBadRequest || se.Code != "module_disabled" ||
			!strings.Contains(se.Message, "the acme module") {
			t.Errorf("disabled: Check(%+v) = %+v, want 400 module_disabled naming acme", sel, se)
		}
		state = Failed
		if se := r.Check(sel); se == nil || se.Status != http.StatusServiceUnavailable || se.Code != "module_unavailable" {
			t.Errorf("failed: Check(%+v) = %+v, want 503 module_unavailable", sel, se)
		}
		state = Serving
		if se := r.Check(sel); se != nil {
			t.Errorf("serving: Check(%+v) = %+v, want nil", sel, se)
		}
	}
	for _, s := range []State{Disabled, Failed, Serving} {
		state = s
		want := []string{}
		if s == Serving {
			want = []string{"acme-cli"}
		}
		if got := r.ServingHarnesses(); !slices.Equal(got, want) {
			t.Errorf("state %d: ServingHarnesses = %v, want %v", s, got, want)
		}
	}
}

func TestKeysAskOnlyServingOwnersTheSelectionNames(t *testing.T) {
	state := Serving
	r := withAcme(t, &state)
	if keys := r.Keys(moduleapi.AgentSelection{Model: "other-large"}, moduleapi.ViaDashboard); len(keys) != 0 {
		t.Errorf("a vessel acme does not serve mounts %v, want nothing", keys)
	}
	keys := r.Keys(moduleapi.AgentSelection{Harness: "acme-cli", Model: "acme/big"}, moduleapi.ViaSpawner)
	if len(keys) != 1 || keys[0].Kind != "acme" || keys[0].Missing.Message != "spawner acme/big" {
		t.Errorf("keys = %+v, want one acme key worded for the spawner", keys)
	}
	state = Disabled
	if keys := r.Keys(moduleapi.AgentSelection{Harness: "acme-cli"}, moduleapi.ViaSpawner); len(keys) != 0 {
		t.Errorf("a switched-off module was asked: %v", keys)
	}
	state = Serving
	r.Withdraw("acme")
	if keys := r.Keys(moduleapi.AgentSelection{Harness: "acme-cli"}, moduleapi.ViaSpawner); len(keys) != 0 {
		t.Errorf("a withdrawn module was asked: %v", keys)
	}
}

// A hook that panics adds nothing, and the module's healthy hooks still answer.
func TestAHookThatPanicsAddsNothing(t *testing.T) {
	ctx := context.Background()
	r := New()
	r.Log = quiet
	if err := r.Declare("acme", acme, func() State { return Serving }); err != nil {
		t.Fatal(err)
	}
	read := func(context.Context, string) (map[string][]byte, error) {
		return map[string][]byte{"k": []byte("v")}, nil
	}
	var reported []string
	for _, err := range []error{
		r.AddKeys("acme", func(moduleapi.AgentSelection, moduleapi.SpawnVia) []moduleapi.AgentKey { panic("boom") }),
		r.AddKeys("acme", acmeKeys),
		r.AddMounts("acme", read, func(context.Context, moduleapi.AgentMountRequest, map[string][]byte) (map[string]string, *moduleapi.SpawnError) {
			panic("boom")
		}),
		r.AddMounts("acme", read, func(context.Context, moduleapi.AgentMountRequest, map[string][]byte) (map[string]string, *moduleapi.SpawnError) {
			return map[string]string{"k": "K"}, nil
		}),
		r.AddReports("acme", func(context.Context, moduleapi.AgentReport) *moduleapi.UsageLimit { panic("boom") }),
		r.AddReports("acme", func(_ context.Context, rep moduleapi.AgentReport) *moduleapi.UsageLimit {
			reported = append(reported, rep.Chat.Vessel)
			return nil
		}),
	} {
		if err != nil {
			t.Fatal(err)
		}
	}
	sel := moduleapi.AgentSelection{Provider: "acme"}
	if keys := r.Keys(sel, moduleapi.ViaSpawner); len(keys) != 1 {
		t.Errorf("keys = %+v, want the healthy hook's one", keys)
	}
	refs, refuse, err := r.MountOwner(ctx, secrets("user-a"), sel, moduleapi.ViaSpawner, "user-a", Pick{}, nil)
	if err != nil || refuse != nil || len(refs) != 1 || len(refs[0].EnvMapping) != 1 || refs[0].EnvMapping["k"] != "K" {
		t.Errorf("MountOwner = %+v, %v, %v, want the healthy hook's one key", refs, refuse, err)
	}
	r.Report(ctx, "acme-cli", moduleapi.AgentReport{Chat: moduleapi.ChatRef{Vessel: "mine"}})
	r.Report(ctx, "beta", moduleapi.AgentReport{Chat: moduleapi.ChatRef{Vessel: "other"}})
	if !slices.Equal(reported, []string{"mine"}) {
		t.Errorf("reported = %v, want the acme-cli chat alone", reported)
	}
}

func TestRegistrationsCollideAndSeal(t *testing.T) {
	r := New()
	state := Serving
	if err := r.Core("legacy", moduleapi.AgentIDs{Harnesses: []string{"acme-cli"}}, nil); err != nil {
		t.Fatal(err)
	}
	if err := r.Declare("acme", acme, func() State { return state }); err == nil {
		t.Error("a module claiming core's harness was accepted")
	}
	if err := r.AddKeys("ghost", acmeKeys); err == nil {
		t.Error("keys from a module that declared nothing were accepted")
	}
	if err := r.Declare("wide", moduleapi.AgentIDs{ModelPrefixes: []string{"acme"}}, func() State { return state }); err != nil {
		t.Fatal(err)
	}
	if err := r.Declare("narrow", moduleapi.AgentIDs{ModelPrefixes: []string{"acme/x"}}, func() State { return state }); err == nil {
		t.Error("an overlapping model prefix was accepted")
	}
	if err := r.Declare("case-dup", moduleapi.AgentIDs{ModelPrefixes: []string{"ACME/y"}}, func() State { return state }); err == nil {
		t.Error("a case-variant overlapping model prefix was accepted")
	}
	if err := r.AddKeys("wide", acmeKeys); err != nil {
		t.Fatal(err)
	}
	if keys := r.Keys(moduleapi.AgentSelection{Model: "ACME/model-1"}, moduleapi.ViaSpawner); len(keys) != 1 {
		t.Errorf("mixed-case model prefix keys = %+v, want 1", keys)
	}
	r.Seal()
	if err := r.AddKeys("wide", acmeKeys); !errors.Is(err, ErrSealed) {
		t.Errorf("AddKeys after Seal = %v, want ErrSealed", err)
	}
}

type store map[string]poseidonv1alpha1.CredentialRef

func (s store) AgentKeyRef(_ context.Context, kind, _ string) (poseidonv1alpha1.CredentialRef, bool, error) {
	if kind == "broken" {
		return poseidonv1alpha1.CredentialRef{}, false, errors.New("k8s down")
	}
	ref, ok := s[kind]
	return ref, ok, nil
}

func TestMount(t *testing.T) {
	ctx := context.Background()
	prior := poseidonv1alpha1.CredentialRef{SecretRef: "user", EnvMapping: map[string]string{"t": "PRIOR_TOKEN"}}
	st := store{"acme": {SecretRef: "user", EnvMapping: map[string]string{"ACME_KEY": "ACME_KEY"}}}
	keys := []moduleapi.AgentKey{{Kind: "acme", Label: "Acme"}, {Kind: "gone", Label: "Gone"}}

	out, missing, err := Mount(ctx, st, keys, "user-a", []poseidonv1alpha1.CredentialRef{prior})
	if err != nil {
		t.Fatal(err)
	}
	if len(out) != 1 || out[0].EnvMapping["ACME_KEY"] != "ACME_KEY" || out[0].EnvMapping["t"] == "" {
		t.Errorf("refs = %+v, want the acme key merged into the user's Secret", out)
	}
	if missing == nil || missing.Status != http.StatusPreconditionRequired || missing.Code != "needs_gone_key" {
		t.Errorf("missing = %+v, want the default 428 for the absent key", missing)
	}

	_, _, err = Mount(ctx, st, []moduleapi.AgentKey{{Kind: "broken", Label: "Broken"}}, "", nil)
	var le *LookupError
	if !errors.As(err, &le) || err.Error() != "check the Broken key: k8s down" {
		t.Errorf("err = %v, want a LookupError worded for the key", err)
	}
}

// secrets names every owner's credential Secret alike; "" is an owner without one.
type secrets string

func (s secrets) OwnerSecret(context.Context, string) (string, bool, error) {
	return string(s), s != "", nil
}

type creds struct {
	store
	secrets
}

// TestMountOwner: a module mounts what its owner holds on any vessel, refuses only a vessel on its
// own ids without it, and never mounts a key the owner lacks.
func TestMountOwner(t *testing.T) {
	ctx := context.Background()
	prior := poseidonv1alpha1.CredentialRef{SecretRef: "shared", EnvMapping: map[string]string{"S": "S"}}
	own, other := moduleapi.AgentSelection{Harness: "acme-cli"}, moduleapi.AgentSelection{Harness: "beta"}
	token := map[string][]byte{"acme-token": []byte("t")}
	// mountToken mounts acme-token, refusing every vessel without it and any choice but "main".
	mountToken := func(_ context.Context, req moduleapi.AgentMountRequest, keys map[string][]byte) (map[string]string, *moduleapi.SpawnError) {
		switch {
		case req.Choice != "" && req.Choice != "main":
			return nil, &moduleapi.SpawnError{Status: http.StatusNotFound, Code: "token_not_found"}
		case len(keys["acme-token"]) > 0:
			return map[string]string{"acme-token": "ACME_TOKEN"}, nil
		}
		return nil, &moduleapi.SpawnError{Status: http.StatusPreconditionRequired, Code: "missing_credentials"}
	}
	nameGhost := func(context.Context, moduleapi.AgentMountRequest, map[string][]byte) (map[string]string, *moduleapi.SpawnError) {
		return map[string]string{"ghost": "GHOST"}, nil
	}
	for _, tc := range []struct {
		name    string
		state   State
		hook    moduleapi.AgentMounts
		keys    map[string][]byte
		readErr error
		sel     moduleapi.AgentSelection
		pick    Pick
		all     bool
		want    string // refs as Secret:env…, or the refusal's code, or "err"
	}{
		{name: "its own vessel mounts the owner's token", hook: mountToken, keys: token, sel: own, want: "shared:S user-a:ACME_TOKEN"},
		{name: "another vessel mounts it too", hook: mountToken, keys: token, sel: other, want: "shared:S user-a:ACME_TOKEN"},
		{name: "its own vessel without it is refused", hook: mountToken, sel: own, want: "missing_credentials"},
		{name: "another vessel without it is not", hook: mountToken, sel: other, want: "shared:S"},
		{name: "a choice the module lacks", hook: mountToken, keys: token, sel: own, pick: Pick{TokenID: "spare"}, want: "token_not_found"},
		{name: "a choice named for it on another vessel", hook: mountToken, keys: token, sel: other,
			pick: Pick{Module: "acme", TokenID: "spare"}, want: "token_not_found"},
		{name: "a choice for a module with no mounts", hook: mountToken, keys: token, sel: own,
			pick: Pick{Module: "beta", TokenID: "main"}, want: "unknown_login_module"},
		{name: "a choice on a harness no module serves", hook: mountToken, keys: token, sel: other,
			pick: Pick{TokenID: "main"}, want: "unknown_login_module"},
		{name: "a key the owner lacks mounts nothing", hook: nameGhost, keys: token, sel: own, want: "shared:S"},
		{name: "a switched-off module is not asked", state: Disabled, hook: mountToken, sel: own, want: "shared:S"},
		{name: "a read that fails", hook: mountToken, readErr: errors.New("k8s down"), sel: own, want: "err"},
		{name: "MountAll adds the keys sel bills against", hook: mountToken, keys: token, sel: own, all: true,
			want: "shared:S user-a:ACME_KEY,ACME_TOKEN"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := New()
			r.Log = quiet
			if err := r.Declare("acme", acme, func() State { return tc.state }); err != nil {
				t.Fatal(err)
			}
			read := func(context.Context, string) (map[string][]byte, error) { return tc.keys, tc.readErr }
			if err := r.AddMounts("acme", read, tc.hook); err != nil {
				t.Fatal(err)
			}
			if err := r.AddKeys("acme", acmeKeys); err != nil {
				t.Fatal(err)
			}
			who, refs := "user-a", []poseidonv1alpha1.CredentialRef{prior}
			var out []poseidonv1alpha1.CredentialRef
			var refuse *moduleapi.SpawnError
			var err error
			if tc.all {
				st := creds{store{"acme": {SecretRef: "user-a", EnvMapping: map[string]string{"acme": "ACME_KEY"}}}, "user-a"}
				out, refuse, err = r.MountAll(ctx, st, tc.sel, moduleapi.ViaSpawner, who, tc.pick, refs)
			} else {
				out, refuse, err = r.MountOwner(ctx, secrets("user-a"), tc.sel, moduleapi.ViaSpawner, who, tc.pick, refs)
			}
			got := "err"
			switch {
			case err != nil:
				var le *LookupError
				if !errors.As(err, &le) || le.Label != "acme" {
					t.Errorf("err = %v, want a LookupError naming acme", err)
				}
			case refuse != nil:
				got = refuse.Code
			default:
				var parts []string
				for _, ref := range out {
					envs := slices.Sorted(maps.Values(ref.EnvMapping))
					parts = append(parts, ref.SecretRef+":"+strings.Join(envs, ","))
				}
				got = strings.Join(parts, " ")
			}
			if got != tc.want {
				t.Errorf("got %q, want %q", got, tc.want)
			}
			if (err != nil || refuse != nil) && !reflect.DeepEqual(out, refs) {
				t.Errorf("a refusal or error returned %+v, want the refs unchanged", out)
			}
		})
	}
}

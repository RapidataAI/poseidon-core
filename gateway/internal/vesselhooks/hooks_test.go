package vesselhooks

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"slices"
	"testing"

	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
	"github.com/RapidataAI/poseidon-core/pkg/vesselspec"
)

var quiet = slog.New(slog.NewTextHandler(io.Discard, nil))

func opts() vesselspec.Options {
	return vesselspec.Options{Name: "session-x", OwnerID: "u-a", OwnerEmail: "a@example.com"}
}

func runner(c *moduleapi.VesselCreate) { c.Runner = true }

func TestNoHooksKeepTheDefaults(t *testing.T) {
	var none *Hooks
	if none.New(t.Context(), vesselspec.Defaults{}, opts()).Spec.RunnerEnabled {
		t.Fatal("nil hooks attached the runner")
	}
	on := vesselspec.Defaults{RunnerEnabled: true}
	if !none.New(t.Context(), on, opts()).Spec.RunnerEnabled || !(&Hooks{}).New(t.Context(), on, opts()).Spec.RunnerEnabled {
		t.Fatal("hooks dropped a runner the defaults asked for")
	}
}

// A hook sees the vessel, can only switch the runner on, and a panic costs only its own say.
func TestHooksOnlyWiden(t *testing.T) {
	h := &Hooks{Log: quiet}
	var saw moduleapi.VesselCreate
	if err := h.OnCreate("watcher", func(c *moduleapi.VesselCreate) { saw = *c }); err != nil {
		t.Fatal(err)
	}
	_ = h.OnCreate("runs", runner)
	_ = h.OnCreate("clearer", func(c *moduleapi.VesselCreate) { c.Runner = false })
	_ = h.OnCreate("panicker", func(*moduleapi.VesselCreate) { panic("boom") })
	v := h.New(t.Context(), vesselspec.Defaults{}, opts())
	if !v.Spec.RunnerEnabled {
		t.Fatal("a later hook or a panic cleared the runner")
	}
	if saw.Name != "session-x" || saw.OwnerID != "u-a" || saw.Runner {
		t.Fatalf("the hook saw %+v", saw)
	}
	h.Withdraw("runs")
	if h.New(t.Context(), vesselspec.Defaults{}, opts()).Spec.RunnerEnabled {
		t.Fatal("a withdrawn hook still ran")
	}
	h2 := &Hooks{Log: quiet}
	_ = h2.OnCreate("half", func(c *moduleapi.VesselCreate) { c.Runner = true; panic("after setting") })
	if h2.New(t.Context(), vesselspec.Defaults{}, opts()).Spec.RunnerEnabled {
		t.Fatal("a hook that panicked kept its change")
	}
}

// keyStore holds one Secret per key kind; a kind in failing cannot be read.
type keyStore struct {
	secrets map[string]string
	failing map[string]bool
}

func (k keyStore) AgentKeyRef(_ context.Context, kind, _ string) (poseidonv1alpha1.CredentialRef, bool, error) {
	if k.failing[kind] {
		return poseidonv1alpha1.CredentialRef{}, false, errors.New("apiserver down")
	}
	name, ok := k.secrets[kind]
	if !ok {
		return poseidonv1alpha1.CredentialRef{}, false, nil
	}
	return poseidonv1alpha1.CredentialRef{SecretRef: name, EnvMapping: map[string]string{"KEY": "KEY"}}, true, nil
}

func asks(kind string) func(*moduleapi.VesselCreate) {
	return func(c *moduleapi.VesselCreate) { c.Keys = append(c.Keys, kind) }
}

// A hook's key joins the refs when the store has it and its env var is not mounted yet; a missing,
// unreadable or panicking hook's key never fails the create.
func TestHooksMountTheKeysTheyAskFor(t *testing.T) {
	bundle := poseidonv1alpha1.CredentialRef{SecretRef: "bundle"}
	d := vesselspec.Defaults{CredentialRefs: []poseidonv1alpha1.CredentialRef{bundle}}
	h := &Hooks{Log: quiet, Creds: keyStore{
		secrets: map[string]string{"openrouter": "shared", "blown": "never"},
		failing: map[string]bool{"broken": true},
	}}
	_ = h.OnCreate("openrouter", asks("openrouter"))
	_ = h.OnCreate("absent", asks("nobody-has-it"))
	_ = h.OnCreate("broken", asks("broken"))
	_ = h.OnCreate("panicker", func(c *moduleapi.VesselCreate) { asks("blown")(c); panic("after asking") })
	secrets := func(v *poseidonv1alpha1.Vessel) (out []string) {
		for _, r := range v.Spec.CredentialRefs {
			out = append(out, r.SecretRef)
		}
		return out
	}
	if got := secrets(h.New(t.Context(), d, opts())); !slices.Equal(got, []string{"bundle", "shared"}) {
		t.Fatalf("defaults-only vessel mounts %v, want the bundle and the shared key", got)
	}
	o := opts()
	o.CredentialRefs = []poseidonv1alpha1.CredentialRef{{SecretRef: "shared", EnvMapping: map[string]string{"OTHER": "OTHER"}}}
	v := h.New(t.Context(), d, o)
	if got := secrets(v); !slices.Equal(got, []string{"shared"}) || len(v.Spec.CredentialRefs[0].EnvMapping) != 2 {
		t.Fatalf("a vessel already on the Secret mounts %+v, want one merged ref", v.Spec.CredentialRefs)
	}
	if len(o.CredentialRefs[0].EnvMapping) != 1 || len(d.CredentialRefs) != 1 {
		t.Fatal("mounting a key rewrote the caller's refs")
	}
	o.CredentialRefs = []poseidonv1alpha1.CredentialRef{{SecretRef: "personal", EnvMapping: map[string]string{"KEY": "KEY"}}}
	if got := secrets(h.New(t.Context(), d, o)); !slices.Equal(got, []string{"personal"}) {
		t.Fatalf("a vessel that already mounts the key from its surface mounts %v, want that one alone", got)
	}
	if got := secrets((&Hooks{Log: quiet, list: h.list}).New(t.Context(), d, opts())); !slices.Equal(got, []string{"bundle"}) {
		t.Fatalf("hooks without a store mount %v", got)
	}
}

type payerKeys func(kind, userID string) (poseidonv1alpha1.CredentialRef, bool, error)

func (f payerKeys) AgentKeyRef(_ context.Context, kind, userID string) (poseidonv1alpha1.CredentialRef, bool, error) {
	return f(kind, userID)
}

// A credential switch re-resolves each asked-for key for the new payer and drops whatever mounted it
// before; a profile vessel or an unreadable key keeps its refs.
func TestRemountResolvesKeysForThePayer(t *testing.T) {
	ref := func(secret string, envs ...string) poseidonv1alpha1.CredentialRef {
		r := poseidonv1alpha1.CredentialRef{SecretRef: secret, EnvMapping: map[string]string{}}
		for _, e := range envs {
			r.EnvMapping[e] = e
		}
		return r
	}
	personal := payerKeys(func(_, userID string) (poseidonv1alpha1.CredentialRef, bool, error) {
		return ref("user-"+userID, "KEY"), true, nil
	})
	broken := payerKeys(func(string, string) (poseidonv1alpha1.CredentialRef, bool, error) {
		return poseidonv1alpha1.CredentialRef{}, false, errors.New("apiserver down")
	})
	switched := []poseidonv1alpha1.CredentialRef{ref("bundle"), ref("user-u-b", "PANE"),
		ref("shared", "KEY", "OTHER")}
	cases := []struct {
		name    string
		store   payerKeys
		profile string
		want    []poseidonv1alpha1.CredentialRef
	}{
		{"key moves to the payer", personal, "", []poseidonv1alpha1.CredentialRef{ref("bundle"),
			ref("user-u-b", "PANE", "KEY"), ref("shared", "OTHER")}},
		{"profile vessel untouched", personal, "triage", switched},
		{"unreadable key untouched", broken, "", switched},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := &Hooks{Log: quiet, Creds: tc.store}
			_ = h.OnCreate("openrouter", asks("openrouter"))
			v := &poseidonv1alpha1.Vessel{Spec: poseidonv1alpha1.VesselSpec{OwnerID: "u-a", Profile: tc.profile}}
			in := slices.Clone(switched)
			got := h.Remount(t.Context(), v, "u-b", in)
			if fmt.Sprint(got) != fmt.Sprint(tc.want) {
				t.Fatalf("refs = %v, want %v", got, tc.want)
			}
			if fmt.Sprint(in) != fmt.Sprint(switched) {
				t.Fatal("Remount rewrote the caller's refs")
			}
		})
	}
}

func TestSealRefusesLateHooks(t *testing.T) {
	h := &Hooks{}
	if err := h.OnCreate("x", nil); err == nil {
		t.Fatal("a nil hook was accepted")
	}
	h.Seal()
	if err := h.OnCreate("x", runner); !errors.Is(err, ErrSealed) {
		t.Fatalf("after Seal = %v", err)
	}
}

// Every stop hook hears each stop, a panic costs only its own, and a withdrawn or late one
// never runs.
func TestStopHooksHearEveryStop(t *testing.T) {
	var none *Hooks
	none.Stopped(context.Background(), "session-x")
	h := &Hooks{Log: quiet}
	var heard []string
	if err := h.OnStop("x", nil); err == nil {
		t.Fatal("a nil stop hook was accepted")
	}
	_ = h.OnStop("panicker", func(context.Context, string) { panic("boom") })
	_ = h.OnStop("beta", func(_ context.Context, v string) { heard = append(heard, "beta:"+v) })
	_ = h.OnStop("other", func(_ context.Context, v string) { heard = append(heard, "other:"+v) })
	h.Stopped(context.Background(), "session-x")
	h.Withdraw("beta")
	h.Stopped(context.Background(), "session-y")
	h.Seal()
	if err := h.OnStop("late", func(context.Context, string) {}); !errors.Is(err, ErrSealed) {
		t.Fatalf("a stop hook after Seal = %v", err)
	}
	if want := []string{"beta:session-x", "other:session-x", "other:session-y"}; !slices.Equal(heard, want) {
		t.Fatalf("heard %v, want %v", heard, want)
	}
}

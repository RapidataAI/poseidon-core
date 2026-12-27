package modhost

import (
	"context"
	"errors"
	"testing"

	"github.com/RapidataAI/poseidon-core/pkg/chatapi"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
	"github.com/RapidataAI/poseidon-core/pkg/writerunsapi"
)

type greeter interface{ Greet() string }

type hello struct{}

func (hello) Greet() string { return "hello" }

// A module hands its API only to the modules that require it, and only once its Provision succeeded.
func TestServicesReachOnlyTheModulesThatRequireTheOfferer(t *testing.T) {
	var got string
	var missing bool
	offerer := fakeModule{man: manifest("base", dash("/api/base")), provision: func(h moduleapi.Host) error {
		h.Services().Offer("base.greeter", hello{})
		return nil
	}}
	user := fakeModule{man: manifest("plugin", dash("/api/plugin"), "base"), provision: func(h moduleapi.Host) error {
		v, ok := h.Services().Use("base.greeter")
		if g, isGreeter := v.(greeter); ok && isGreeter {
			got = g.Greet()
		}
		_, found := h.Services().Use("base.nothing")
		missing = !found
		return nil
	}}
	stranger := fakeModule{man: manifest("stranger", dash("/api/stranger")), provision: func(h moduleapi.Host) error {
		h.Services().Use("base.greeter")
		return nil
	}}
	squatter := fakeModule{man: manifest("squatter", dash("/api/squatter")), provision: func(h moduleapi.Host) error {
		h.Services().Offer("base.other", hello{})
		return nil
	}}
	failing := fakeModule{man: manifest("broken", dash("/api/broken")), provision: func(h moduleapi.Host) error {
		h.Services().Offer("broken.greeter", hello{})
		return errors.New("boom")
	}}
	h, _, _ := boot(t, nil, offerer, user, stranger, squatter, failing)
	if got != "hello" || !missing {
		t.Fatalf("the requiring module got %q (missing name reported %v)", got, missing)
	}
	for _, id := range []string{"stranger", "squatter"} {
		if st := h.byID[id].status(); st != StatusFailed {
			t.Errorf("%s = %s; using a module it doesn't require, or offering in another's name, must fail it", id, st)
		}
	}
	if _, ok := h.services["base.other"]; ok {
		t.Error("a name outside the offerer's namespace was published")
	}
	if _, ok := h.services["broken.greeter"]; ok {
		t.Error("a module whose Provision failed still offered its service")
	}
}

// A module that uses another boots after it and reaches its offers while it is on, and stays
// on without it.
func TestUsesIsAnOptionalRequirement(t *testing.T) {
	for _, enabled := range []string{"base,plugin", "plugin"} {
		var got string
		offerer := fakeModule{man: manifest("base", dash("/api/base")), provision: func(h moduleapi.Host) error {
			h.Services().Offer("base.greeter", hello{})
			return nil
		}}
		man := manifest("plugin", dash("/api/plugin"))
		man.Uses = []string{"base"}
		user := fakeModule{man: man, provision: func(h moduleapi.Host) error {
			if v, ok := h.Services().Use("base.greeter"); ok {
				got = v.(greeter).Greet()
			}
			return nil
		}}
		h, _, _ := boot(t, map[string]string{EnvEnabled: enabled}, user, offerer)
		if st := h.byID["plugin"].status(); st != StatusOK {
			t.Fatalf("%s: plugin = %s, want ok", enabled, st)
		}
		if want := map[bool]string{true: "hello", false: ""}[enabled == "base,plugin"]; got != want {
			t.Errorf("%s: plugin got %q, want %q", enabled, got, want)
		}
	}
}

type bot struct{ name string }

func (b bot) DirectMessage(context.Context, string, string) error { return errors.New(b.name) }
func (b bot) PostToSpace(context.Context, string, string) error   { return errors.New(b.name) }

// Any module may offer the shared chat Messenger, the first in the registry holding it; any module
// reaches it through chatapi.Of. A value that is no Messenger, or a typed nil, fails its offerer.
func TestSharedChatMessenger(t *testing.T) {
	offerValue := func(id, name string, v any) fakeModule {
		return fakeModule{man: manifest(id, dash("/api/"+id)), provision: func(h moduleapi.Host) error {
			h.Services().Offer(name, v)
			return nil
		}}
	}
	offer := func(id, name string) fakeModule { return offerValue(id, name, bot{id}) }
	for _, c := range []struct {
		name   string
		offers []fakeModule
		want   string
		failed string
	}{
		{"a platform offers it", []fakeModule{offer("slack", chatapi.MessengerService)}, "slack", ""},
		{"a second platform keeps the first's", []fakeModule{offer("slack", chatapi.MessengerService),
			offer("teams", chatapi.MessengerService)}, "slack", ""},
		{"registry order, not boot order, picks it", []fakeModule{offer("slack", chatapi.MessengerService),
			offer("example-chat", chatapi.MessengerService)}, "slack", ""},
		{"none offered", nil, chatapi.ErrOff.Error(), ""},
		{"a value that is no Messenger fails its offerer", []fakeModule{offerValue("slack", chatapi.MessengerService, hello{}),
			offer("teams", chatapi.MessengerService)}, "teams", "slack"},
		{"a typed nil fails its offerer", []fakeModule{offerValue("slack", chatapi.MessengerService, (*bot)(nil)),
			offer("teams", chatapi.MessengerService)}, "teams", "slack"},
	} {
		t.Run(c.name, func(t *testing.T) {
			var msgr chatapi.Messenger
			sender := fakeModule{man: manifest("sender", dash("/api/sender")), provision: func(h moduleapi.Host) error {
				msgr = chatapi.Of(h.Services())
				return nil
			}}
			mods := []moduleapi.Module{sender}
			for _, o := range c.offers {
				mods = append(mods, o)
			}
			h, _, _ := boot(t, nil, mods...)
			if err := msgr.DirectMessage(context.Background(), "a@example.com", "hi"); err == nil || err.Error() != c.want {
				t.Errorf("chatapi.Of reached %v, want %s", err, c.want)
			}
			for _, o := range c.offers {
				want := map[bool]Status{true: StatusFailed, false: StatusOK}[o.man.ID == c.failed]
				if st := h.byID[o.man.ID].status(); st != want {
					t.Errorf("%s = %s, want %s", o.man.ID, st, want)
				}
			}
		})
	}
}

// An offer under a core service name must be a non-nil value of that service's type.
func TestCheckOffersRefusesWrongType(t *testing.T) {
	var nilRegistry *writerunsapi.Registry
	for _, tc := range []struct {
		name  string
		offer any
		ok    bool
	}{
		{"right type", &writerunsapi.Registry{}, true},
		{"wrong type", "registry", false},
		{"typed nil", nilRegistry, false},
	} {
		m := &module{man: moduleapi.Manifest{ID: writerunsapi.ModuleID}, offers: map[string]any{writerunsapi.ServiceName: tc.offer}}
		if err := checkOffers(m); (err == nil) != tc.ok {
			t.Errorf("%s: checkOffers = %v", tc.name, err)
		}
	}
}

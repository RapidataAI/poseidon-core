package extpoints

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
)

func chatOverlay(keys ...string) moduleapi.ChatOverlay {
	return moduleapi.ChatOverlay{Keys: keys, Read: func(context.Context, moduleapi.Viewer, []moduleapi.ChatOverlayRow) ([]map[string]any, error) {
		return nil, nil
	}}
}

func withFacts(o moduleapi.ChatOverlay, names ...string) moduleapi.ChatOverlay {
	for _, n := range names {
		o.Facts = append(o.Facts, moduleapi.ChatFact{Name: n, Type: moduleapi.FactBool, From: func(map[string]any, time.Time) any { return nil }})
	}
	return o
}

func chatAction(http.ResponseWriter, *http.Request, moduleapi.ChatTarget) {}

func keepNone(context.Context, []string) ([]string, error) { return nil, nil }

func hearNone(context.Context, moduleapi.TurnEnd) {}

// A chat contribution colliding with core or another module is refused whole; a running
// module's parts are read, an off one's verbs answer its stub.
func TestChatsRegister(t *testing.T) {
	c := NewChats([]string{"id", "unread"}, []string{"read", "complete"})
	if err := c.Register("alpha", ChatContribution{
		Overlays: []moduleapi.ChatOverlay{withFacts(chatOverlay("pinRank"), "pinned")},
		Keepers:  []moduleapi.ChatKeeper{keepNone},
		TurnEnds: []moduleapi.TurnEndHook{hearNone},
		Actions:  map[string]moduleapi.ChatHandler{"snooze": chatAction},
		Declared: []string{"snooze"},
	}); err != nil {
		t.Fatalf("alpha: %v", err)
	}
	refused := map[string]ChatContribution{
		"a core key":            {Overlays: []moduleapi.ChatOverlay{chatOverlay("unread")}},
		"another module's key":  {Overlays: []moduleapi.ChatOverlay{chatOverlay("pinRank")}},
		"a key twice":           {Overlays: []moduleapi.ChatOverlay{chatOverlay("a", "a")}},
		"a non-camel key":       {Overlays: []moduleapi.ChatOverlay{chatOverlay("Pin")}},
		"an overlay w/o Read":   {Overlays: []moduleapi.ChatOverlay{{Keys: []string{"x"}}}},
		"a core fact":           {Overlays: []moduleapi.ChatOverlay{withFacts(chatOverlay(), "done")}},
		"another module's fact": {Overlays: []moduleapi.ChatOverlay{withFacts(chatOverlay(), "pinned")}},
		"a fact twice":          {Overlays: []moduleapi.ChatOverlay{withFacts(chatOverlay(), "x.y", "x.y")}},
		"a bad fact name":       {Overlays: []moduleapi.ChatOverlay{withFacts(chatOverlay(), "Pin-Rank")}},
		"a nil keeper":          {Keepers: []moduleapi.ChatKeeper{nil}},
		"a nil turn-end hook":   {TurnEnds: []moduleapi.TurnEndHook{nil}},
		"a core verb":           {Declared: []string{"read"}},
		"another module's verb": {
			Actions: map[string]moduleapi.ChatHandler{"snooze": chatAction}, Declared: []string{"snooze"},
		},
		"an undeclared verb": {Actions: map[string]moduleapi.ChatHandler{"mute": chatAction}},
	}
	for name, contrib := range refused {
		if err := c.Register("other", contrib); err == nil {
			t.Errorf("%s: registered", name)
		}
	}
	if err := c.Declare("off", []string{"mute"}); err != nil {
		t.Fatal(err)
	}
	c.SetState(states(map[string]string{"off": CodeDisabled}))
	c.Seal()

	if got := c.Overlays(); len(got) != 1 || got[0].Module != "alpha" {
		t.Fatalf("overlays = %+v", got)
	}
	if got := c.Keepers(); len(got) != 1 {
		t.Fatalf("keepers = %+v", got)
	}
	if got := c.TurnEnds(); len(got) != 1 || got[0].Module != "alpha" {
		t.Fatalf("turn-end hooks = %+v", got)
	}
	for verb, want := range map[string]ChatRoute{
		"snooze": {Module: "alpha"},
		"mute":   {Module: "off", Off: CodeDisabled},
	} {
		got, ok := c.Action(verb)
		if !ok || got.Module != want.Module || got.Off != want.Off || (got.Handle != nil) != (want.Off == "") {
			t.Errorf("Action(%q) = %+v, %v", verb, got, ok)
		}
	}
	if _, ok := c.Action("unknown"); ok {
		t.Error("an undeclared verb routes")
	}
	mustPanic(t, "a register after Seal", func() { _ = c.Register("late", ChatContribution{}) })
	var none *Chats
	if none.Overlays() != nil || none.Keepers() != nil || none.TurnEnds() != nil || none.Metrics() != nil {
		t.Fatal("a nil registry must read as empty")
	}
}

// The first running module that links a ref wins; a panicking or off module's linker is skipped.
func TestChatsImageLink(t *testing.T) {
	c := NewChats(nil, nil)
	linker := func(prefix, link string) moduleapi.ChatImageLink {
		return func(_ context.Context, owner, ref string) (string, bool) {
			if owner != "riley@example.com" || len(ref) < len(prefix) || ref[:len(prefix)] != prefix {
				return "", false
			}
			return link, true
		}
	}
	panics := func(context.Context, string, string) (string, bool) { panic("boom") }
	for module, l := range map[string]moduleapi.ChatImageLink{
		"broken": panics, "off": linker("ref:", "https://off"), "dump": linker("ref:", "https://dump"),
	} {
		if err := c.Register(module, ChatContribution{Images: []moduleapi.ChatImageLink{l}}); err != nil {
			t.Fatal(err)
		}
	}
	if err := c.Register("nil", ChatContribution{Images: []moduleapi.ChatImageLink{nil}}); err == nil {
		t.Error("a nil image linker registered")
	}
	c.SetState(states(map[string]string{"off": CodeDisabled}))
	c.Seal()

	if link, ok := c.ImageLink(context.Background(), "riley@example.com", "ref:a"); !ok || link != "https://dump" {
		t.Errorf("ImageLink = %q, %v; want the dump's", link, ok)
	}
	if _, ok := c.ImageLink(context.Background(), "ana@example.com", "ref:a"); ok {
		t.Error("linked another owner's ref")
	}
	var none *Chats
	if _, ok := none.ImageLink(context.Background(), "riley@example.com", "ref:a"); ok {
		t.Error("a nil registry linked")
	}
}

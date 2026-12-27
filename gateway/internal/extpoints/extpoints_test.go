package extpoints

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
)

func noHook(context.Context, pgx.Tx, moduleapi.WorkEvent) error { return nil }

func mustPanic(t *testing.T, what string, f func()) {
	t.Helper()
	defer func() {
		if recover() == nil {
			t.Fatalf("%s did not panic", what)
		}
	}()
	f()
}

func states(m map[string]string) State { return func(id string) string { return m[id] } }

func TestFeatureHooksSealAndState(t *testing.T) {
	f := NewWorkHooks()
	f.Add("board", noHook)
	f.Add("ideas", noHook)
	f.AddConversationCheck("notes", func(context.Context, string) (string, bool, error) { return "", false, nil })
	f.SetState(states(map[string]string{"ideas": CodeUnavailable}))
	f.Seal()

	if got := f.Hooks(); len(got) != 1 || got[0].Module != "board" {
		t.Fatalf("live hooks = %+v, want board's only", got)
	}
	if got := f.ConversationChecks(); len(got) != 1 {
		t.Fatalf("checks = %+v", got)
	}
	mustPanic(t, "a hook after Seal", func() { f.Add("late", noHook) })
	mustPanic(t, "a check after Seal", func() { f.AddConversationCheck("late", nil) })

	var nilHooks *WorkHooks
	if nilHooks.Hooks() != nil || nilHooks.ConversationChecks() != nil || nilHooks.Metrics() != nil {
		t.Fatal("a nil registry must read as empty")
	}
}

type fakeLister struct{}

func (fakeLister) List(context.Context, moduleapi.SessionQuery) ([]moduleapi.CardRef, bool) {
	return nil, true
}

func overlay(keys ...string) moduleapi.SessionOverlay {
	return moduleapi.SessionOverlay{Keys: keys, Read: func(context.Context, moduleapi.Viewer, []moduleapi.OverlayRow) ([]map[string]any, error) {
		return nil, nil
	}}
}

func action(http.ResponseWriter, *http.Request, string) {}

// Boot validation: a contribution colliding with core or with another module is refused
// whole, and nothing of it is committed.
func TestSessionsRegisterRefusesCollisions(t *testing.T) {
	s := NewSessions([]string{"name", "workState"}, []string{"reassign", "workstate"})
	if err := s.Register("board", Contribution{
		Lister:      fakeLister{},
		Overlays:    []moduleapi.SessionOverlay{overlay("priority", "tags")},
		Actions:     map[string]moduleapi.SessionAction{"tags": action},
		Annotations: []string{"poseidon.codes/tags"},
		Declared:    []string{"tags", "sprint"},
	}); err != nil {
		t.Fatalf("board: %v", err)
	}

	cases := map[string]Contribution{
		"a second lister":             {Lister: fakeLister{}},
		"a core key":                  {Overlays: []moduleapi.SessionOverlay{overlay("workState")}},
		"another module's key":        {Overlays: []moduleapi.SessionOverlay{overlay("tags")}},
		"its own key twice":           {Overlays: []moduleapi.SessionOverlay{overlay("a"), overlay("a")}},
		"a key that is not camelCase": {Overlays: []moduleapi.SessionOverlay{overlay("Bad-Key")}},
		"an overlay without Read":     {Overlays: []moduleapi.SessionOverlay{{Keys: []string{"x"}}}},
		"a Pending overlay without a summary": {Overlays: []moduleapi.SessionOverlay{func() moduleapi.SessionOverlay {
			o := overlay("held")
			o.Pending = true
			return o
		}()}},
		"an undeclared action":         {Actions: map[string]moduleapi.SessionAction{"x": action}},
		"a core verb":                  {Declared: []string{"workstate"}, Actions: map[string]moduleapi.SessionAction{"workstate": action}},
		"another module's verb":        {Declared: []string{"sprint"}},
		"another module's annotation":  {Annotations: []string{"poseidon.codes/tags"}},
		"an annotation claimed twice":  {Annotations: []string{"a/b", "a/b"}},
		"an action without a handler":  {Declared: []string{"x"}, Actions: map[string]moduleapi.SessionAction{"x": nil}},
		"an empty annotation key":      {Annotations: []string{""}},
		"a core annotation key":        {Annotations: []string{"poseidon.codes/chat-space"}},
		"a core annotation prefix":     {Annotations: []string{"poseidon.codes/chat-session-abc"}},
		"a core rewind prefix":         {Annotations: []string{"poseidon.codes/chat-rewind-base"}},
		"an invalid annotation key":    {Annotations: []string{"bad key with spaces"}},
		"a declared core verb, no act": {Declared: []string{"reassign"}},
	}
	for name, c := range cases {
		c.Overlays = append(c.Overlays, overlay("committedOnlyIfValid"))
		if err := s.Register("other", c); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	if owner := s.KeyOwner("committedOnlyIfValid"); owner != "" {
		t.Fatalf("a refused contribution was partly committed (key owned by %q)", owner)
	}
	if err := s.Register("other", Contribution{Overlays: []moduleapi.SessionOverlay{overlay("committedOnlyIfValid")}}); err != nil {
		t.Fatalf("a valid contribution after refusals: %v", err)
	}
}

func TestSessionsActionsAndState(t *testing.T) {
	s := NewSessions(nil, []string{"workstate"})
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(s.Register("board", Contribution{
		Lister: fakeLister{}, Overlays: []moduleapi.SessionOverlay{overlay("tags")},
		Actions: map[string]moduleapi.SessionAction{"tags": action}, Declared: []string{"tags"},
		Annotations: []string{"poseidon.codes/tags"},
	}))
	must(s.Declare("ideas", []string{"idea"}))
	state := map[string]string{}
	s.SetState(states(state))
	s.Seal()

	if r, ok := s.Action("tags"); !ok || r.Handle == nil || r.Off != "" || r.Module != "board" {
		t.Fatalf("tags = %+v %v", r, ok)
	}
	if r, ok := s.Action("idea"); !ok || r.Handle != nil || r.Module != "ideas" {
		t.Fatalf("a declared verb with no handler = %+v %v", r, ok)
	}
	if _, ok := s.Action("frobnicate"); ok {
		t.Fatal("an undeclared verb routed")
	}

	state["board"] = CodeUnavailable
	if r, _ := s.Action("tags"); r.Off != CodeUnavailable {
		t.Fatalf("a failed module's action = %+v", r)
	}
	if _, ok := s.Lister(); ok {
		t.Fatal("a failed module's lister still lists")
	}
	if len(s.Overlays()) != 0 {
		t.Fatal("a failed module's overlay still applies")
	}
	if got := s.Owned("board"); len(got) != 1 || !strings.HasSuffix(got[0], "/tags") || s.OwnerOf(got[0]) != "board" {
		t.Fatalf("owned = %v", got)
	}
	mustPanic(t, "Register after Seal", func() { _ = s.Register("late", Contribution{}) })
	mustPanic(t, "Declare after Seal", func() { _ = s.Declare("late", nil) })
}

package modhost

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/RapidataAI/poseidon-core/gateway/internal/extpoints"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi/moduletest"
)

type nopLister struct{}

func (nopLister) List(context.Context, moduleapi.SessionQuery) ([]moduleapi.CardRef, bool) {
	return nil, true
}

func readNothing(_ context.Context, _ moduleapi.Viewer, rows []moduleapi.OverlayRow) ([]map[string]any, error) {
	return make([]map[string]any, len(rows)), nil
}

func nopHook(context.Context, pgx.Tx, moduleapi.WorkEvent) error { return nil }

func nopAction(w http.ResponseWriter, _ *http.Request, _ string) { w.WriteHeader(http.StatusNoContent) }

func actions(verbs ...string) moduleapi.Paths { return moduleapi.Paths{SessionActions: verbs} }

// registerAll is a Provision that uses every registration on both points.
func registerAll(verb, key string) func(h moduleapi.Host) error {
	return func(h moduleapi.Host) error {
		h.Work().OnTracked(nopHook)
		h.Work().MarkConversations(func(context.Context, string) (string, bool, error) { return "", false, nil })
		h.Work().OnStateChanged(func(context.Context, moduleapi.WorkChange) {})
		h.Work().ShowLineage(func(context.Context, []string) (map[string]moduleapi.Lineage, error) { return nil, nil })
		h.Sessions().SetLister(nopLister{})
		h.Sessions().Overlay(moduleapi.SessionOverlay{Keys: []string{key}, Read: readNothing})
		h.Sessions().Action(verb, nopAction)
		h.Sessions().OwnAnnotation("poseidon.codes/" + key)
		return nil
	}
}

func provisionWork(t *testing.T, vars map[string]string, mods ...moduleapi.Module) (*Host, Services) {
	t.Helper()
	h, err := newListed(Config{Modules: mods, Getenv: env(vars), Log: quiet})
	if err != nil {
		t.Fatal(err)
	}
	svc := Services{
		WorkHooks:     extpoints.NewWorkHooks(),
		SessionPoints: extpoints.NewSessions([]string{"name", "workState"}, []string{"workstate"}),
		Sessions:      fakeCore{},
	}
	h.Provision(context.Background(), svc)
	return h, svc
}

// A module's hooks, lister, overlays, actions and annotations reach core's registries
// under its id once its Provision returned nil; then the registries are sealed.
func TestProvisionCommitsWorkContributions(t *testing.T) {
	h, svc := provisionWork(t, nil,
		fakeModule{man: manifest("board", actions("tags", "sprint")), provision: registerAll("tags", "tags")})
	if got := svc.WorkHooks.Hooks(); len(got) != 1 || got[0].Module != "board" {
		t.Fatalf("hooks = %+v", got)
	}
	if got := svc.WorkHooks.ConversationChecks(); len(got) != 1 || got[0].Module != "board" {
		t.Fatalf("checks = %+v", got)
	}
	if c, l := svc.WorkHooks.ChangeHooks(), svc.WorkHooks.Lineages(); len(c) != 1 || c[0].Module != "board" ||
		len(l) != 1 || l[0].Module != "board" {
		t.Fatalf("change hooks = %+v, lineages = %+v", c, l)
	}
	if l, ok := svc.SessionPoints.Lister(); !ok || l.Module != "board" {
		t.Fatalf("lister = %+v %v", l, ok)
	}
	if r, ok := svc.SessionPoints.Action("tags"); !ok || r.Handle == nil || r.Off != "" {
		t.Fatalf("tags = %+v", r)
	}
	if r, ok := svc.SessionPoints.Action("sprint"); !ok || r.Handle != nil || r.Module != "board" || r.Off != "" {
		t.Fatalf("a declared verb with no handler = %+v %v", r, ok)
	}
	if svc.SessionPoints.OwnerOf("poseidon.codes/tags") != "board" {
		t.Fatal("the annotation is not the board's")
	}
	if status := h.byID["board"].status(); status != StatusOK {
		t.Fatalf("board = %s", status)
	}
	mustPanic(t, "a registry write after Provision", func() { svc.WorkHooks.Add("late", nopHook) })
}

func mustPanic(t *testing.T, what string, f func()) {
	t.Helper()
	defer func() {
		if recover() == nil {
			t.Fatalf("%s did not panic", what)
		}
	}()
	f()
}

// A contribution that collides with core or with another module fails that module whole:
// nothing of it is committed, its routes are gone, and its declared verbs answer 503.
func TestProvisionFailsACollidingContribution(t *testing.T) {
	cases := map[string]func(h moduleapi.Host) error{
		"an undeclared verb": func(h moduleapi.Host) error { h.Sessions().Action("frobnicate", nopAction); return nil },
		"a core key": func(h moduleapi.Host) error {
			h.Sessions().Overlay(moduleapi.SessionOverlay{Keys: []string{"workState"}, Read: readNothing})
			return nil
		},
		"a second lister": func(h moduleapi.Host) error {
			h.Sessions().SetLister(nopLister{})
			h.Sessions().SetLister(nopLister{})
			return nil
		},
		"another module's key": func(h moduleapi.Host) error {
			h.Work().OnTracked(nopHook)
			h.Sessions().Overlay(moduleapi.SessionOverlay{Keys: []string{"tags"}, Read: readNothing})
			return nil
		},
		"an error after registering": func(h moduleapi.Host) error {
			h.Work().OnTracked(nopHook)
			h.Sessions().Action("idea", nopAction)
			return errors.New("boom")
		},
	}
	for name, provision := range cases {
		h, svc := provisionWork(t, nil,
			fakeModule{man: manifest("board", actions("tags")), provision: registerAll("tags", "tags")},
			fakeModule{man: manifest("ideas", actions("idea")), provision: provision})
		if h.byID["ideas"].status() != StatusFailed {
			t.Errorf("%s: ideas = %s, want failed", name, h.byID["ideas"].status())
			continue
		}
		if got := svc.WorkHooks.Hooks(); len(got) != 1 || got[0].Module != "board" {
			t.Errorf("%s: hooks = %+v, want only the board's", name, got)
		}
		if r, ok := svc.SessionPoints.Action("idea"); !ok || r.Handle != nil || r.Off != extpoints.CodeUnavailable {
			t.Errorf("%s: idea = %+v %v, want the failed module's stub", name, r, ok)
		}
	}
}

// A disabled module registers nothing; its declared verbs answer its 404 stub, and a
// module that fails at mount takes its contributions down with it.
func TestDisabledAndFailedModulesStubTheirActions(t *testing.T) {
	_, svc := provisionWork(t, map[string]string{unlisted: "board"},
		fakeModule{man: manifest("board", actions("tags")), provision: registerAll("tags", "tags")})
	if r, ok := svc.SessionPoints.Action("tags"); !ok || r.Handle != nil || r.Off != extpoints.CodeDisabled || r.Module != "board" {
		t.Fatalf("a disabled module's verb = %+v %v", r, ok)
	}
	if len(svc.WorkHooks.Hooks()) != 0 {
		t.Fatal("a disabled module registered a hook")
	}

	h, svc := provisionWork(t, nil,
		fakeModule{man: manifest("board", actions("tags")), provision: registerAll("tags", "tags")})
	h.fail(h.byID["board"], "mount", errors.New("later"))
	if r, _ := svc.SessionPoints.Action("tags"); r.Off != extpoints.CodeUnavailable {
		t.Fatalf("a module failed at mount still serves its action: %+v", r)
	}
	if len(svc.WorkHooks.Hooks()) != 0 || len(svc.SessionPoints.Overlays()) != 0 {
		t.Fatal("a module failed at mount still hooks or overlays")
	}
	if _, ok := svc.SessionPoints.Lister(); ok {
		t.Fatal("a module failed at mount still lists")
	}
}

type fakeCore struct{}

func (fakeCore) Live(context.Context) ([]moduleapi.LiveVessel, error) {
	return []moduleapi.LiveVessel{{Name: "session-a", Annotations: map[string]string{
		"poseidon.codes/tags": `["x"]`, "poseidon.codes/secret": "core's",
	}}}, nil
}

func (fakeCore) Cards(_ context.Context, module string, _ moduleapi.Viewer, refs []moduleapi.CardRef, _ moduleapi.CardOptions) ([]moduleapi.SessionCard, error) {
	return []moduleapi.SessionCard{{Name: module, JSON: json.RawMessage(`{}`)}}, nil
}

func (fakeCore) Card(context.Context, moduleapi.Viewer, string) (json.RawMessage, error) {
	return json.RawMessage(`{}`), nil
}

func (fakeCore) SetAnnotation(_ context.Context, _ moduleapi.Viewer, vessel, key string, _ *string) (json.RawMessage, error) {
	return json.Marshal(map[string]string{vessel: key})
}

func (fakeCore) Delete(context.Context, moduleapi.Viewer, string) error { return nil }

// A module sees only the annotations it owns, may set only those, and renders cards as
// itself; its registrations after Provision panic.
func TestModuleSessionsAreScopedToTheModule(t *testing.T) {
	var host moduleapi.Host
	_, _ = provisionWork(t, nil, fakeModule{man: manifest("board", actions("tags")), provision: func(h moduleapi.Host) error {
		host = h
		return registerAll("tags", "tags")(h)
	}})
	ctx := context.Background()
	live, err := host.Sessions().Live(ctx)
	if err != nil || len(live) != 1 || len(live[0].Annotations) != 1 || live[0].Annotations["poseidon.codes/tags"] != `["x"]` {
		t.Fatalf("live = %+v, %v", live, err)
	}
	if _, err := host.Sessions().SetAnnotation(ctx, moduleapi.Viewer{}, "session-a", "poseidon.codes/secret", nil); err == nil {
		t.Fatal("a module set an annotation it does not own")
	}
	if raw, err := host.Sessions().SetAnnotation(ctx, moduleapi.Viewer{}, "session-a", "poseidon.codes/tags", nil); err != nil || string(raw) != `{"session-a":"poseidon.codes/tags"}` {
		t.Fatalf("own annotation = %s, %v", raw, err)
	}
	if cards, err := host.Sessions().Cards(ctx, moduleapi.Viewer{}, nil, moduleapi.CardOptions{}); err != nil || cards[0].Name != "board" {
		t.Fatalf("cards rendered as %+v, %v", cards, err)
	}
	mustPanic(t, "OnTracked after Provision", func() { host.Work().OnTracked(nopHook) })
	mustPanic(t, "Action after Provision", func() { host.Sessions().Action("tags", nopAction) })
	if _, err := host.Work().Track(ctx, "session-a"); err == nil {
		t.Fatal("a host main gave no work service answered Track")
	}
}

// moduletest fails the same registration mistakes the gateway fails a module on.
func TestModuletestRefusesWhatTheHostRefuses(t *testing.T) {
	mustPanic(t, "an undeclared verb under moduletest", func() {
		moduletest.New(t, fakeModule{man: manifest("board", actions("tags")), provision: func(h moduleapi.Host) error {
			h.Sessions().Action("sprint", nopAction)
			return nil
		}})
	})
	mustPanic(t, "a second lister under moduletest", func() {
		moduletest.New(t, fakeModule{man: manifest("board", moduleapi.Paths{}), provision: func(h moduleapi.Host) error {
			h.Sessions().SetLister(nopLister{})
			h.Sessions().SetLister(nopLister{})
			return nil
		}})
	})
}

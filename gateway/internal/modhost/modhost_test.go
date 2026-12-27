package modhost

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"
	"github.com/RapidataAI/poseidon-core/gateway/internal/agentapi"
	"github.com/RapidataAI/poseidon-core/gateway/internal/agents"
	"github.com/RapidataAI/poseidon-core/gateway/internal/auth"
	"github.com/RapidataAI/poseidon-core/gateway/internal/authz"
	"github.com/RapidataAI/poseidon-core/gateway/internal/chatstore"
	"github.com/RapidataAI/poseidon-core/gateway/internal/inbox"
	"github.com/RapidataAI/poseidon-core/gateway/internal/packs"
	"github.com/RapidataAI/poseidon-core/gateway/internal/vessel"
	"github.com/RapidataAI/poseidon-core/gateway/internal/vesselhooks"
	"github.com/RapidataAI/poseidon-core/pkg/chatapi"
	"github.com/RapidataAI/poseidon-core/pkg/chatsession"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi/moduletest"
	"github.com/RapidataAI/poseidon-core/pkg/obs"
	"github.com/RapidataAI/poseidon-core/pkg/sharedpolicy"
	"github.com/RapidataAI/poseidon-core/pkg/vcsbus"
)

type fakeModule struct {
	man       moduleapi.Manifest
	provision func(h moduleapi.Host) error
}

func (f fakeModule) Manifest() moduleapi.Manifest { return f.man }

func (f fakeModule) Provision(_ context.Context, h moduleapi.Host) error {
	if f.provision == nil {
		return nil
	}
	return f.provision(h)
}

func manifest(id string, paths moduleapi.Paths, requires ...string) moduleapi.Manifest {
	return moduleapi.Manifest{ID: id, Title: strings.ToUpper(id), Owners: []string{"@owner"}, Requires: requires, Paths: paths}
}

func dash(prefixes ...string) moduleapi.Paths { return moduleapi.Paths{Dashboard: prefixes} }

var quiet = slog.New(slog.NewTextHandler(io.Discard, nil))

func env(kv map[string]string) func(string) string { return func(k string) string { return kv[k] } }

// unlisted is a test-only env key: the comma-separated ids newListed leaves out of ENABLED.
const unlisted = "test.unlisted"

// newListed is New for a deployment whose ENABLED lists every module cfg compiles in but the
// unlisted ones, unless cfg.Getenv sets ENABLED itself.
func newListed(cfg Config) (*Host, error) {
	get := cfg.Getenv
	if get == nil {
		get = func(string) string { return "" }
	}
	off := idList(get(unlisted))
	ids := make([]string, 0, len(cfg.Modules))
	for _, m := range cfg.Modules {
		if id := m.Manifest().ID; !slices.Contains(off, id) {
			ids = append(ids, id)
		}
	}
	cfg.Getenv = func(k string) string {
		if v := get(k); k != EnvEnabled || v != "" {
			return v
		}
		return strings.Join(ids, ",")
	}
	return New(cfg)
}

type recorded struct{ key, text, kind string }

type fakeChats struct {
	mu  sync.Mutex
	got []recorded
}

func (f *fakeChats) AppendAction(_ context.Context, source, key, text string, a chatstore.MsgAction) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.got = append(f.got, recorded{source + "|" + key, text, a.Kind})
	return nil
}

// boot runs the host the way gateway/server does and returns the mux with a stand-in SPA at "/".
// Dashboard callers sign in with X-User; agent callers name their vessel with X-Vessel.
func boot(t *testing.T, vars map[string]string, mods ...moduleapi.Module) (*Host, http.Handler, *fakeChats) {
	t.Helper()
	h, err := newListed(Config{Modules: mods, Getenv: env(vars), Log: quiet})
	if err != nil {
		t.Fatal(err)
	}
	h.Provision(context.Background(), Services{Authz: moduletest.AllowAll{}})
	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "<html>spa</html>") })
	chats := &fakeChats{}
	h.Mount(mux, Surfaces{
		Dashboard: func(next http.Handler) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if u := r.Header.Get("X-User"); u != "" {
					r = r.WithContext(auth.WithUser(r.Context(), &auth.User{Email: u, Name: "N", Sub: "sub-" + u}))
				}
				next.ServeHTTP(w, r)
			})
		},
		Agent: func(next http.Handler) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				name := r.Header.Get("X-Vessel")
				if name == "" {
					http.Error(w, "missing vessel", http.StatusUnauthorized)
					return
				}
				v := &poseidonv1alpha1.Vessel{
					ObjectMeta: metav1.ObjectMeta{Name: name, Annotations: map[string]string{
						vessel.ChatSessionAnnotationPrefix + "chat-1": chatsession.DashboardChatSpace + "|chat-1",
					}},
					Spec: poseidonv1alpha1.VesselSpec{OwnerEmail: "owner@example.com", OwnerName: "Owner"},
				}
				next.ServeHTTP(w, r.WithContext(agentapi.WithVessel(r.Context(), v)))
			})
		},
		Notes: &agentapi.ActionNotes{Chats: chats},
	})
	return h, mux, chats
}

func serve(h http.Handler, method, target string, header map[string]string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, target, strings.NewReader(`{}`))
	for k, v := range header {
		r.Header.Set(k, v)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

func echoViewer(w http.ResponseWriter, r *http.Request) {
	v, ok := moduleapi.ViewerFromContext(r.Context())
	moduleapi.WriteJSON(w, map[string]any{"ok": ok, "viewer": v, "id": r.PathValue("id")})
}

func TestEnabledModuleServesItsRoutesBehindTheSurfaceAuth(t *testing.T) {
	notes := fakeModule{man: manifest("notes", moduleapi.Paths{Dashboard: []string{"/api/notes-x"}, Agent: []string{"/agent/notes-x"}}),
		provision: func(h moduleapi.Host) error {
			h.Chats().Kinds("notesx")
			h.Dashboard().HandleFunc("GET /api/notes-x/{id}", echoViewer)
			h.Agent().Handle("/agent/notes-x", http.HandlerFunc(echoViewer), moduleapi.Noted(
				func(c moduleapi.AgentCall) (string, moduleapi.ChatAction, bool) {
					return "Touched " + c.Query.Get("id"), moduleapi.ChatAction{Kind: "notesx.touch", Ref: c.Query.Get("id")}, true
				}))
			return nil
		}}
	_, mux, chats := boot(t, nil, notes)

	w := serve(mux, "GET", "/api/notes-x/n1", map[string]string{"X-User": "a@example.com"})
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"Email":"a@example.com"`) ||
		!strings.Contains(w.Body.String(), `"Surface":"dashboard"`) || !strings.Contains(w.Body.String(), `"id":"n1"`) {
		t.Fatalf("dashboard route = %d %s", w.Code, w.Body)
	}
	if w = serve(mux, "GET", "/api/notes-x/n1", nil); !strings.Contains(w.Body.String(), `"ok":false`) {
		t.Fatalf("no signed-in user must mean no viewer: %s", w.Body)
	}
	// Under the prefix but matching no route: the module's 404/405, never the SPA.
	for _, tc := range []struct {
		method, path string
		want         int
	}{{"GET", "/api/notes-x/a/b", 404}, {"DELETE", "/api/notes-x/n1", 405}, {"GET", "/api/notes-x", 404}} {
		if w = serve(mux, tc.method, tc.path, nil); w.Code != tc.want || strings.Contains(w.Body.String(), "spa") {
			t.Errorf("%s %s = %d %q, want %d from the module", tc.method, tc.path, w.Code, w.Body, tc.want)
		}
	}

	if w = serve(mux, "POST", "/agent/notes-x?id=n2", nil); w.Code != http.StatusUnauthorized {
		t.Fatalf("agent route without a vessel = %d", w.Code)
	}
	w = serve(mux, "POST", "/agent/notes-x?id=n2", map[string]string{"X-Vessel": "session-a", agentapi.SessionHeader: "chat-1"})
	if !strings.Contains(w.Body.String(), `"Vessel":"session-a"`) || !strings.Contains(w.Body.String(), `"VesselOwnerEmail":"owner@example.com"`) ||
		!strings.Contains(w.Body.String(), `"Email":""`) {
		t.Fatalf("agent viewer = %s", w.Body)
	}
	if len(chats.got) != 1 || chats.got[0].text != "Touched n2" || chats.got[0].kind != "notesx.touch" ||
		chats.got[0].key != chatstore.SourceDashboard+"|chat-1" {
		t.Fatalf("notes = %+v", chats.got)
	}
	serve(mux, "POST", "/agent/notes-x?id=n2", map[string]string{"X-Vessel": "session-a", agentapi.SessionHeader: "chat-1"})
	if len(chats.got) != 1 {
		t.Fatalf("a repeat inside the window must stay quiet: %+v", chats.got)
	}
}

var pass = func(next http.Handler) http.Handler { return next }

// Route telemetry is labeled by the gateway mux's pattern: a prefix or a method-less
// route, as core registered it before the move, and never "METHOD /path".
func TestTheGatewayMuxLabelsRoutesAsCoreDid(t *testing.T) {
	m := fakeModule{man: manifest("tele", moduleapi.Paths{Dashboard: []string{"/api/tele"}, Agent: []string{"/agent/tele"}}),
		provision: func(h moduleapi.Host) error {
			h.Dashboard().HandleFunc("POST /api/tele/{id}/ping", echoViewer)
			h.Dashboard().HandleFunc("GET /api/tele", echoViewer)
			h.Agent().Handle("/agent/tele/edit", http.HandlerFunc(echoViewer), moduleapi.Quiet("test"))
			h.Agent().Handle("/agent/tele/{rest...}", http.HandlerFunc(echoViewer), moduleapi.Quiet("test"))
			return nil
		}}
	h, err := newListed(Config{Modules: []moduleapi.Module{m}, Log: quiet})
	if err != nil {
		t.Fatal(err)
	}
	h.Provision(context.Background(), Services{Authz: moduletest.AllowAll{}})
	mux := http.NewServeMux()
	h.Mount(mux, Surfaces{Dashboard: pass, Agent: pass})
	for target, want := range map[string]string{
		"POST /api/tele/x/ping": "/api/tele/",
		"GET /api/tele":         "/api/tele",
		"POST /agent/tele/edit": "/agent/tele/edit",
		"GET /agent/tele/a/b":   "/agent/tele/{rest...}",
	} {
		method, path, _ := strings.Cut(target, " ")
		if _, pattern := mux.Handler(httptest.NewRequest(method, path, nil)); pattern != want {
			t.Errorf("%s: gateway pattern = %q, want %q", target, pattern, want)
		}
	}
	if h.byID["tele"].status() != StatusOK {
		t.Fatal("a method-less catch-all must mount next to its prefix")
	}
}

// A module path that is, covers or sits inside a core route fails that module: core keeps
// the path, and the gateway mux never panics at boot.
func TestAModuleReachingACoreRouteFailsInsteadOfPanicking(t *testing.T) {
	core := []string{"/api/notes", "/api/notes/", "/api/sessions/", "/agent/notes/create", "/webhook/", "/"}
	mods := []moduleapi.Module{
		fakeModule{man: manifest("same", dash("/api/notes"))},
		fakeModule{man: manifest("inside", dash("/api/sessions/x"))},
		fakeModule{man: manifest("covers", moduleapi.Paths{Agent: []string{"/agent/notes"}, Dashboard: []string{"/api/covers"}})},
		fakeModule{man: manifest("hook", moduleapi.Paths{Webhook: []string{"/webhook/hook"}, Dashboard: []string{"/api/hook"}})},
		fakeModule{man: manifest("listing", dash("/api/modules"))},
		fakeModule{man: manifest("off", dash("/api/sessions/off"))},
		fakeModule{man: manifest("needs-same", dash("/api/needs-same"), "same")},
	}
	h, err := newListed(Config{Modules: mods, Getenv: env(map[string]string{unlisted: "off"}), Log: quiet})
	if err != nil {
		t.Fatal(err)
	}
	h.Provision(context.Background(), Services{Authz: moduletest.AllowAll{}})
	mux := http.NewServeMux()
	for _, c := range core {
		mux.HandleFunc(c, func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "core") })
	}
	h.Mount(mux, Surfaces{Dashboard: pass, Agent: pass, Core: core})

	for id, want := range map[string]Status{"same": StatusFailed, "inside": StatusFailed, "covers": StatusFailed,
		"hook": StatusOK, "listing": StatusFailed, "off": StatusDisabled, "needs-same": StatusFailed} {
		if got := h.byID[id].status(); got != want {
			t.Errorf("%s = %s, want %s", id, got, want)
		}
	}
	for _, path := range []string{"/api/notes", "/api/sessions/x", "/api/sessions/off/y", "/agent/notes/create", "/agent/notes"} {
		if w := serve(mux, "GET", path, nil); w.Body.String() != "core" {
			t.Errorf("%s = %d %s; core must keep it", path, w.Code, w.Body)
		}
	}
	if w := serve(mux, "GET", "/api/covers/x", nil); w.Code != http.StatusServiceUnavailable {
		t.Errorf("/api/covers/x = %d; the failed module's other paths answer 503", w.Code)
	}
	if w := serve(mux, "GET", "/api/modules", nil); !strings.Contains(w.Body.String(), `"id":"listing"`) {
		t.Errorf("/api/modules = %s", w.Body)
	}
}

// Inside a subtree core opens, a module path mounts (or its stub does) and the rest of the
// subtree stays core's; a path that is or covers the subtree still fails.
func TestAModuleMountsInsideAnOpenCoreSubtree(t *testing.T) {
	core := []string{"/api/sessions", "/api/sessions/"}
	inside := func(h moduleapi.Host) error {
		h.Dashboard().HandleFunc("/api/sessions/jots", func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "jots") })
		return nil
	}
	mods := []moduleapi.Module{
		fakeModule{man: manifest("jots", dash("/api/sessions/jots")), provision: inside},
		fakeModule{man: manifest("off", dash("/api/sessions/off"))},
	}
	mount := func(mods []moduleapi.Module) (*Host, *http.ServeMux) {
		h, err := newListed(Config{Modules: mods, Getenv: env(map[string]string{unlisted: "off"}), Log: quiet})
		if err != nil {
			t.Fatal(err)
		}
		h.Provision(context.Background(), Services{Authz: moduletest.AllowAll{}})
		mux := http.NewServeMux()
		for _, c := range core {
			mux.HandleFunc(c, func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "core") })
		}
		h.Mount(mux, Surfaces{Dashboard: pass, Agent: pass, Core: core, Open: []string{"/api/sessions/"}})
		return h, mux
	}
	h, mux := mount(mods)
	if h.byID["jots"].status() != StatusOK || h.byID["off"].status() != StatusDisabled {
		t.Fatalf("jots = %s, off = %s", h.byID["jots"].status(), h.byID["off"].status())
	}
	if covers, _ := mount([]moduleapi.Module{fakeModule{man: manifest("covers", dash("/api/sessions"))}}); covers.byID["covers"].status() != StatusFailed {
		t.Error("a module path that is the open subtree's root must fail")
	}
	for path, want := range map[string]string{
		"/api/sessions/jots":       "jots",
		"/api/sessions/jots/x":     "404 page not found\n",
		"/api/sessions/off/x":      `{"error":"module_disabled","module":"off"}` + "\n",
		"/api/sessions":            "core",
		"/api/sessions/session-ab": "core",
		"/api/sessions/jotsx":      "core",
	} {
		if w := serve(mux, "GET", path, nil); w.Body.String() != want {
			t.Errorf("%s = %d %q, want %q", path, w.Code, w.Body, want)
		}
	}
}

// A streaming handler must still see an http.Flusher through every wrapper.
func TestMountedRoutesKeepTheFlusher(t *testing.T) {
	m := fakeModule{man: manifest("stream", dash("/api/stream")), provision: func(h moduleapi.Host) error {
		h.Dashboard().HandleFunc("GET /api/stream", func(w http.ResponseWriter, _ *http.Request) {
			if _, ok := w.(http.Flusher); !ok {
				http.Error(w, "no flusher", http.StatusInternalServerError)
				return
			}
			_, _ = io.WriteString(w, "flushed")
		})
		return nil
	}}
	_, mux, _ := boot(t, nil, m)
	srv := httptest.NewServer(mux)
	defer srv.Close()
	res, err := http.Get(srv.URL + "/api/stream")
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if b, _ := io.ReadAll(res.Body); string(b) != "flushed" {
		t.Fatalf("stream = %d %s", res.StatusCode, b)
	}
}

func TestDisabledAndFailedModulesAnswerWithStubs(t *testing.T) {
	off := fakeModule{man: manifest("off", moduleapi.Paths{Dashboard: []string{"/api/off"}, Agent: []string{"/agent/off"},
		Webhook: []string{"/webhook/off"}, Page: []string{"/auth/off"}}),
		provision: func(moduleapi.Host) error { t.Fatal("a disabled module must not be provisioned"); return nil }}
	broken := fakeModule{man: manifest("broken", dash("/api/broken")), provision: func(h moduleapi.Host) error {
		h.Dashboard().HandleFunc("GET /api/broken", echoViewer)
		return errors.New("no upstream")
	}}
	dependent := fakeModule{man: manifest("dependent", dash("/api/dependent"), "broken")}
	h, mux, _ := boot(t, map[string]string{EnvEnabled: "broken,dependent,phantom"}, off, broken, dependent)

	for _, tc := range []struct {
		path   string
		status int
		body   string
	}{
		{"/api/off", 404, `{"error":"module_disabled","module":"off"}`},
		{"/api/off/deep/path", 404, `{"error":"module_disabled","module":"off"}`},
		{"/agent/off/x", 404, `{"error":"module_disabled","module":"off"}`},
		{"/webhook/off/x", 404, `{"error":"module_disabled","module":"off"}`},
		{"/auth/off/callback?code=x", 404, `{"error":"module_disabled","module":"off"}`},
		{"/api/broken", 503, `{"error":"module_unavailable","module":"broken"}`},
		{"/api/dependent/x", 503, `{"error":"module_unavailable","module":"dependent"}`},
		{"/api/offline", 200, "<html>spa</html>"},
	} {
		w := serve(mux, "GET", tc.path, nil)
		if w.Code != tc.status || strings.TrimSpace(w.Body.String()) != tc.body {
			t.Errorf("%s = %d %s, want %d %s", tc.path, w.Code, w.Body, tc.status, tc.body)
		}
	}

	w := serve(mux, "GET", "/api/modules", map[string]string{"X-User": "a@example.com"})
	var list []moduleInfo
	if err := json.Unmarshal(w.Body.Bytes(), &list); err != nil {
		t.Fatalf("/api/modules = %s", w.Body)
	}
	got := map[string]string{}
	for _, m := range list {
		got[m.ID] = string(m.Status)
		if m.ID == "off" && (m.Enabled || m.Title != "OFF" || len(m.Owners) != 1) {
			t.Errorf("off = %+v", m)
		}
	}
	if len(list) != 3 || got["off"] != "disabled" || got["broken"] != "failed" || got["dependent"] != "failed" {
		t.Fatalf("/api/modules = %s", w.Body)
	}
	if ids := h.EnabledIDs(); strings.Join(ids, ",") != "broken,dependent" {
		t.Fatalf("enabled ids = %v", ids)
	}
}

func TestRequiresDecideOrderAndSwitchOffDependents(t *testing.T) {
	var order []string
	mod := func(id string, requires ...string) moduleapi.Module {
		return fakeModule{man: manifest(id, dash("/api/"+id), requires...), provision: func(moduleapi.Host) error {
			order = append(order, id)
			return nil
		}}
	}
	h, _, _ := boot(t, map[string]string{unlisted: "base2"},
		mod("top", "mid"), mod("mid", "base"), mod("base"), mod("leaf", "base2"), mod("base2"))
	if strings.Join(order, ",") != "base,mid,top" {
		t.Fatalf("provision order = %v, want requirements first", order)
	}
	if ids := h.EnabledIDs(); strings.Join(ids, ",") != "top,mid,base" {
		t.Fatalf("enabled = %v; leaf requires the disabled base2", ids)
	}

	_, err := newListed(Config{Log: quiet, Modules: []moduleapi.Module{mod("a", "b"), mod("b", "c"), mod("c", "a")}})
	if err == nil || !strings.Contains(err.Error(), "cycle") {
		t.Fatalf("cycle = %v", err)
	}
}

func settingModule(id, def string, requires ...string) fakeModule {
	man := manifest(id, dash("/api/"+id), requires...)
	man.Settings = []moduleapi.Setting{{Env: "LIMIT", Kind: moduleapi.SettingInt, Default: def}}
	return fakeModule{man: man}
}

func helmModule(id, path string) fakeModule {
	m := settingModule(id, "1")
	m.man.Settings[0].Helm = path
	return m
}

func editableModule(id string) fakeModule {
	m := settingModule(id, "1")
	m.man.Settings[0].Editable, m.man.Settings[0].Label = true, "Limit"
	return m
}

// An edit reaches the next Settings(), never one already taken, and an editable setting read in Provision is a
// mistake: nothing would see the edit. Misuse hears it, and an undeclared seam.
func TestEditableSettingsAreSnapshots(t *testing.T) {
	rows, bad := map[string]string{"LIMIT": "2"}, []string{}
	var host moduleapi.Host
	m := editableModule("m")
	m.provision = func(h moduleapi.Host) error { host = h; h.Settings().Int("LIMIT"); h.Memory(); return nil }
	h, err := newListed(Config{Modules: []moduleapi.Module{m}, Log: quiet, Saved: func(string) map[string]string { return rows },
		Misuse: func(_ string, err error) { bad = append(bad, err.Error()) }})
	if err != nil {
		t.Fatal(err)
	}
	h.Provision(context.Background(), Services{Authz: moduletest.AllowAll{}})
	before := host.Settings()
	rows = map[string]string{"LIMIT": "3"}
	if got, now := before.Int("LIMIT"), host.Settings().Int("LIMIT"); got != 2 || now != 3 {
		t.Errorf("the taken snapshot reads %d and a new one %d, want 2 and 3", got, now)
	}
	if len(bad) != 2 || !strings.Contains(bad[0], "in Provision") || !strings.Contains(bad[1], "memory seam") {
		t.Errorf("reported %q, want the one read in Provision and the undeclared seam", bad)
	}
}

// A malformed setting fails its module and what requires it, before Provision; an undeclared read is logged
// once and answered with the live value.
func TestSettingsAreCheckedBeforeProvision(t *testing.T) {
	var logs strings.Builder
	read := settingModule("reads", "1")
	read.man.Settings, read.provision = nil, func(h moduleapi.Host) error {
		const undeclared = "ALLOWLIST"
		if got := h.Getenv(undeclared) + h.Getenv(undeclared); got != "aa" {
			t.Errorf("an undeclared read = %q, want the live value", got)
		}
		h.Memory()
		h.Memory()
		h.Person()
		return nil
	}
	read.man.Seams = []moduleapi.Seam{moduleapi.SeamPerson}
	bad := settingModule("bad", "1")
	bad.provision = func(moduleapi.Host) error { t.Error("provisioned on a malformed setting"); return nil }
	h, err := newListed(Config{Modules: []moduleapi.Module{bad, fakeModule{man: manifest("needs", dash("/api/needs"), "bad")}, read},
		Getenv: env(map[string]string{"LIMIT": "many", "ALLOWLIST": "a"}), Log: slog.New(slog.NewTextHandler(&logs, nil))})
	if err != nil {
		t.Fatal(err)
	}
	h.Provision(context.Background(), Services{Authz: moduletest.AllowAll{}})
	if got := h.FailedIDs(); !slices.Equal(got, []string{"bad", "needs"}) {
		t.Errorf("failed = %v, want bad and needs", got)
	}
	if !strings.Contains(logs.String(), "LIMIT is ") || strings.Count(logs.String(), "env=ALLOWLIST") != 1 {
		t.Errorf("logs name neither the malformed variable nor the undeclared one exactly once:\n%s", &logs)
	}
	if strings.Count(logs.String(), "seam=memory") != 1 || strings.Contains(logs.String(), "seam=person") {
		t.Errorf("logs do not name the one undeclared seam once:\n%s", &logs)
	}
}

// One module names a shared variable's Helm key; the others declare it without one.
func TestOneModuleOwnsASharedSettingsHelmKey(t *testing.T) {
	if _, err := newListed(Config{Log: quiet, Modules: []moduleapi.Module{settingModule("a", "1"), helmModule("b", "limit"),
		settingModule("c", "1")}}); err != nil {
		t.Error(err)
	}
}

func TestNewRefusesAnInconsistentModuleSet(t *testing.T) {
	for name, mods := range map[string][]moduleapi.Module{
		"duplicate id":     {fakeModule{man: manifest("a", dash("/api/a"))}, fakeModule{man: manifest("a", dash("/api/b"))}},
		"overlapping path": {fakeModule{man: manifest("a", dash("/api/a"))}, fakeModule{man: manifest("b", dash("/api/a/b"))}},
		"invalid manifest": {fakeModule{man: moduleapi.Manifest{ID: "Bad_ID", Title: "x", Owners: []string{"@o"}}}},
		"one agent id twice": {agentModule("first", moduleapi.AgentIDs{Providers: []string{"same"}}, false),
			agentModule("second", moduleapi.AgentIDs{Providers: []string{"same"}}, false)},
		"one setting with two defaults":   {settingModule("a", "1"), settingModule("b", "2")},
		"one setting under two Helm keys": {settingModule("a", "1"), helmModule("b", "x"), helmModule("c", "y")},
		"one editable setting twice":      {editableModule("a"), editableModule("b")},
		"duplicate profile across modules": {
			fakeModule{man: func() moduleapi.Manifest {
				m := manifest("foo", dash("/api/foo"))
				m.Profiles = []moduleapi.Profile{{Name: "foo-bar"}}
				return m
			}()},
			fakeModule{man: func() moduleapi.Manifest {
				m := manifest("foo-bar", dash("/api/foo-bar"))
				m.Profiles = []moduleapi.Profile{{Name: "foo-bar"}}
				return m
			}()},
		},
	} {
		if _, err := newListed(Config{Log: quiet, Modules: mods}); err == nil {
			t.Errorf("%s: want a boot error", name)
		}
	}
}

// A registration mistake or any other panic in Provision fails that module alone.
func TestProvisionPanicsFailOnlyThatModule(t *testing.T) {
	for name, register := range map[string]func(moduleapi.Host){
		"outside its paths": func(h moduleapi.Host) { h.Dashboard().HandleFunc("GET /api/elsewhere", echoViewer) },
		"wrong surface":     func(h moduleapi.Host) { h.Webhook().HandleFunc("/api/p/x", echoViewer) },
		"no note decision":  func(h moduleapi.Host) { h.Agent().Handle("/agent/p", http.NotFoundHandler(), moduleapi.Note{}) },
		"quiet without why": func(h moduleapi.Host) { h.Agent().Handle("/agent/p", http.NotFoundHandler(), moduleapi.Quiet(" ")) },
		"nil dereference":   func(moduleapi.Host) { var m map[string]*int; _ = *m["x"] },
		"twice the pattern": func(h moduleapi.Host) {
			h.Dashboard().HandleFunc("GET /api/p", echoViewer)
			h.Dashboard().HandleFunc("GET /api/p", echoViewer)
		},
	} {
		t.Run(name, func(t *testing.T) {
			m := fakeModule{man: manifest("p", moduleapi.Paths{Dashboard: []string{"/api/p"}, Agent: []string{"/agent/p"}}),
				provision: func(h moduleapi.Host) error { register(h); return nil }}
			ok := fakeModule{man: manifest("ok", dash("/api/ok")), provision: func(h moduleapi.Host) error {
				h.Dashboard().HandleFunc("GET /api/ok", echoViewer)
				return nil
			}}
			h, mux, _ := boot(t, nil, m, ok)
			if got := h.byID["p"].status(); got != StatusFailed {
				t.Fatalf("p = %s", got)
			}
			if w := serve(mux, "GET", "/api/p", nil); w.Code != http.StatusServiceUnavailable {
				t.Fatalf("/api/p = %d %s", w.Code, w.Body)
			}
			if w := serve(mux, "GET", "/api/ok", nil); w.Code != http.StatusOK {
				t.Fatalf("/api/ok = %d", w.Code)
			}
		})
	}
}

func TestWorkersRestartAfterAPanicOrAnEarlyReturnUntilTheContextEnds(t *testing.T) {
	ran := make(chan string, 16)
	var runs int
	m := fakeModule{man: manifest("w", dash("/api/w")), provision: func(h moduleapi.Host) error {
		h.Worker("flaky", func(ctx context.Context) {
			runs++
			switch runs {
			case 1:
				ran <- "panicked"
				panic("boom")
			case 2:
				ran <- "returned"
				return
			}
			ran <- "running"
			<-ctx.Done()
			ran <- "stopped"
		})
		return nil
	}}
	off := fakeModule{man: manifest("off", dash("/api/off")), provision: func(h moduleapi.Host) error {
		h.Worker("never", func(context.Context) { ran <- "never" })
		return nil
	}}
	h, _, _ := boot(t, map[string]string{unlisted: "off"}, m, off)
	h.restartMin, h.restartMax = time.Millisecond, 10*time.Millisecond
	ctx, cancel := context.WithCancel(context.Background())
	h.StartWorkers(ctx)
	for _, want := range []string{"panicked", "returned", "running"} {
		select {
		case got := <-ran:
			if got != want {
				t.Fatalf("got %s, want %s", got, want)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("worker was not restarted to %s", want)
		}
	}
	cancel()
	select {
	case got := <-ran:
		if got != "stopped" {
			t.Fatalf("got %s", got)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("worker did not stop with its context")
	}
	select {
	case got := <-ran:
		t.Fatalf("worker ran again after its context ended: %s", got)
	case <-time.After(50 * time.Millisecond):
	}
}

type denyAuthz struct{}

func (denyAuthz) Can(context.Context, string, moduleapi.Capability) bool { return false }
func (denyAuthz) CanOn(context.Context, string, moduleapi.Permission, string) bool {
	return false
}
func (denyAuthz) Resources(context.Context, string, moduleapi.Permission) ([]string, bool) {
	return nil, false
}
func (denyAuthz) Paused(context.Context, string) error { return nil }

type exportedFieldStubVault struct {
	noVault
	SecretClient string
}
type exportedFieldStubSecrets struct {
	noSecrets
	SecretClient string
}
type exportedFieldStubPersonCreds struct {
	noPersonCredentials
	SecretClient string
}
type exportedFieldStubMemory struct {
	noMemory
	Store string
}
type exportedFieldStubWork struct {
	noWork
	Store string
}

// A module reaches the services main handed Provision; without them the policy refuses, an admin
// check and a user lookup fail, and every other seam answers empty or refuses.
func TestProvisionHandsModulesCoreServices(t *testing.T) {
	ctx := context.Background()
	var got moduleapi.Host
	mod := fakeModule{man: manifest("svc", dash("/api/svc")), provision: func(h moduleapi.Host) error {
		got = h
		return nil
	}}
	fake, talk := &moduletest.Spawner{}, &moduletest.Conversations{}
	runners := &moduletest.Runners{Tokens: map[string]string{"session-x": "runner-token"}}
	for _, svc := range []Services{{}, {
		Spawner:       fake,
		Authz:         denyAuthz{},
		Conversations: talk,
		Runners:       runners,
		VCSProvider:   coreProvider{},
		Vault:         func(string) moduleapi.SecretVault { return exportedFieldStubVault{SecretClient: "raw"} },
		Secrets:       exportedFieldStubSecrets{SecretClient: "raw"},
		PersonCredentials: func(string, ...string) moduleapi.PersonCredentials {
			return exportedFieldStubPersonCreds{SecretClient: "raw"}
		},
		ChatAuthors: agentapi.ChatAuthors{},
		PackMCP:     &packs.MCPIndex{},
		Memory:      exportedFieldStubMemory{Store: "raw"},
		Work:        exportedFieldStubWork{Store: "raw"},
	}} {
		h, err := newListed(Config{Modules: []moduleapi.Module{mod}, Log: quiet})
		if err != nil {
			t.Fatal(err)
		}
		h.Provision(ctx, svc)
		if got.Authz().Can(ctx, "a@example.com", moduleapi.CapLaunchWork) {
			t.Errorf("services %+v: Can = true, want it closed", svc)
		}
		if _, ok, err := got.Users().Lookup(ctx, "a@example.com"); ok || err == nil {
			t.Errorf("services %+v: Lookup without Users = %v, %v; want an error", svc, ok, err)
		}
		_, err = got.Spawner().Spawn(ctx, moduleapi.SpawnRequest{OwnerID: "u-a"}, nil)
		if (svc.Spawner == nil) != errors.Is(err, errNoSpawner) {
			t.Errorf("services %+v: Spawn = %v", svc, err)
		}

		if _, ok, err := got.ChatAuthors().Author(ctx, "session-x", ""); ok || err != nil {
			t.Errorf("Author = %v %v", ok, err)
		}
		if _, err := got.ChatAuthors().Recent(ctx, "session-x", "", 5); err == nil {
			t.Errorf("Recent = %v", err)
		}
		if s, ok, err := got.PackMCP().ForVessel(ctx, "session-x"); ok || err != nil || len(s) != 0 {
			t.Errorf("ForVessel = %v %v %v", s, ok, err)
		}
		if n, err := got.Secrets().Names(ctx, "a@example.com"); len(n) != 0 || err != nil {
			t.Errorf("Names = %v %v", n, err)
		}
		if ns := got.VCSProvider().PrimaryNamespace(); (ns == "acme") != (svc.VCSProvider != nil) {
			t.Errorf("PrimaryNamespace = %q; want core's only when main lent it", ns)
		}
		if svc.VCSProvider == nil {
			if _, err := got.VCSProvider().Summon(ctx, "github", "x", "u-1"); err == nil {
				t.Error("summoned a vessel without core's services")
			}
			if got.VCSProvider().HearsCheckSuites() || got.VCSProvider().HearsPipelines() {
				t.Error("a host without services hears check suites or pipelines")
			}
		}

		c := got.Conversations()
		if svc.Conversations != nil {
			if v, err := c.Start(ctx, moduleapi.Person{Email: "a@example.com"}); err != nil || v == "" || len(talk.Started()) != 1 {
				t.Errorf("Start = %q, %v; core saw %d", v, err, len(talk.Started()))
			}
		} else {
			if _, err := c.Start(ctx, moduleapi.Person{Email: "a@example.com"}); err == nil {
				t.Error("Start without a conversation point must fail")
			}
			if _, err := c.Open(ctx, moduleapi.ChatRef{Vessel: "v"}, moduleapi.Person{Email: "a@example.com"}, ""); err == nil {
				t.Error("Open without a conversation point must fail")
			}
			if dropped, err := c.Detach(ctx, "v"); dropped || err == nil {
				t.Error("Detach without a conversation point must fail")
			}
		}

		r := got.Runners()
		req := httptest.NewRequest(http.MethodPost, "/runner/claim", nil)
		req.Header.Set("Authorization", "Bearer runner-token")
		req.Header.Set("X-Poseidon-Vessel", "session-x")
		if svc.Runners != nil {
			if r == runners {
				t.Errorf("Runners() returned the raw service pointer without an opaque wrapper")
			}
			if v, err := r.Authenticate(req); err != nil || v.Vessel != "session-x" {
				t.Errorf("Authenticate via Runners() = %q, %v; want session-x", v.Vessel, err)
			}
			for name, seam := range map[string]any{
				"Vault":             got.Vault(),
				"Secrets":           got.Secrets(),
				"PersonCredentials": got.PersonCredentials(),
				"Runners":           got.Runners(),
				"ChatAuthors":       got.ChatAuthors(),
				"PackMCP":           got.PackMCP(),
				"Memory":            got.Memory(),
				"Work":              got.Work(),
			} {
				rv := reflect.ValueOf(seam)
				if rv.Kind() == reflect.Pointer {
					rv = rv.Elem()
				}
				if rv.Kind() != reflect.Struct {
					continue
				}
				rt := rv.Type()
				if strings.HasPrefix(rt.Name(), "no") {
					t.Errorf("%s() returned nil-service fallback %s, want live wrapper", name, rt.Name())
				}
				for f := range rt.Fields() {
					if f.IsExported() {
						t.Errorf("%s() exposes exported field %s.%s", name, rt.Name(), f.Name)
					}
				}
			}
			continue
		}
		if v, err := r.Authenticate(req); v.Vessel != "" || !errors.Is(err, errNoRunners) {
			t.Errorf("Authenticate without core's runners = %q, %v", v, err)
		}
		if on, err := r.Enabled(ctx, "session-x"); on || err == nil {
			t.Errorf("Enabled without core's runners = %v, %v", on, err)
		}
		if r.Dispatch(ctx, "session-x", 1) == nil || r.Heartbeat(ctx, "session-x", nil) == nil {
			t.Error("a host without runners dispatched or stamped a heartbeat")
		}
	}
	if len(fake.Requests()) != 1 {
		t.Errorf("the configured Spawner saw %d requests, want 1", len(fake.Requests()))
	}
}

// A failed module is counted by module and stage, so an alert can see what /health
// does not stop: the pod still goes Ready.
func TestAFailedModuleIsCounted(t *testing.T) {
	reader := sdkmetric.NewManualReader()
	metrics, err := obs.NewGatewayMetrics(sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader)))
	if err != nil {
		t.Fatal(err)
	}
	bad := fakeModule{man: manifest("bad", dash("/api/bad")), provision: func(moduleapi.Host) error { return errors.New("no") }}
	h, err := newListed(Config{Modules: []moduleapi.Module{bad, fakeModule{man: manifest("ok", dash("/api/ok"))}}, Log: quiet, Metrics: metrics})
	if err != nil {
		t.Fatal(err)
	}
	h.Provision(context.Background(), Services{Authz: moduletest.AllowAll{}})
	var rm metricdata.ResourceMetrics
	if err := reader.Collect(context.Background(), &rm); err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, sm := range rm.ScopeMetrics {
		for _, m := range sm.Metrics {
			if sum, ok := m.Data.(metricdata.Sum[int64]); ok && m.Name == obs.MetricModulesFailed {
				for _, dp := range sum.DataPoints {
					module, _ := dp.Attributes.Value("module")
					stage, _ := dp.Attributes.Value("stage")
					got = append(got, fmt.Sprintf("%s/%s=%d", module.AsString(), stage.AsString(), dp.Value))
				}
			}
		}
	}
	if !slices.Equal(got, []string{"bad/provision=1"}) {
		t.Fatalf("%s = %v, want bad/provision=1", obs.MetricModulesFailed, got)
	}
}

// Every registry a module writes to refuses a write once its Provision returned.
func TestRegisteringOutsideProvisionPanics(t *testing.T) {
	var late moduleapi.Host
	h, err := newListed(Config{Log: quiet, Modules: []moduleapi.Module{
		fakeModule{man: manifest("late", dash("/api/late")), provision: func(h moduleapi.Host) error {
			late = h
			return nil
		}},
	}})
	if err != nil {
		t.Fatal(err)
	}
	h.Provision(context.Background(), Services{Inbox: inbox.NewRegistry(), VCS: vcsbus.New(), Chats: &agentapi.ChatPoint{},
		Vessels: &vesselhooks.Hooks{Log: quiet}, Agents: agents.New()})
	for name, register := range map[string]func(){
		"inbox source": func() { late.Inbox().Register(bucketSource{Key: "late", Kind: "late", Order: 41}) },
		"VCS listener": func() { late.VCS().OnPush(func(context.Context, moduleapi.PushEvent) error { return nil }) },
		"chat kinds":   func() { late.Chats().Kinds("late") },
		"chat relay":   func() { late.Chats().Relay("late", isTally) },
		"create hook":  func() { late.Vessels().OnCreate(func(*moduleapi.VesselCreate) {}) },
		"stop hook":    func() { late.Vessels().OnStop(func(context.Context, string) {}) },
		"PR resolver": func() {
			late.VCSProvider().ResolvePRs(func(context.Context, []moduleapi.PRRef) map[moduleapi.PRRef]moduleapi.PRStatus { return nil })
		},
		"agent keys": func() {
			late.Agents().Keys(func(moduleapi.AgentSelection, moduleapi.SpawnVia) []moduleapi.AgentKey { return nil })
		},
		"service offer": func() { late.Services().Offer("late.x", hello{}) },
		"fanout":        func() { late.Fanout().Subscribe("x", func(string, []byte) {}) },
	} {
		mustPanic(t, name+" after Provision", register)
	}
}

// An enabled module's own capability is decided by core's policy once Provision ran; a
// switched-off module's is unknown, so refused.
func TestModuleCapabilitiesReachThePolicy(t *testing.T) {
	ctx := context.Background()
	withCap := func(id string) fakeModule {
		man := manifest(id, dash("/api/"+id))
		man.Capabilities = []moduleapi.CapabilityRule{{Capability: moduleapi.Capability(id + ".export"), MinRole: moduleapi.RoleAdmin}}
		man.Permissions = []moduleapi.PermissionRule{{Permission: moduleapi.Permission(id + ".share"), Title: "Share",
			DefaultRole: moduleapi.RoleMember}}
		man.Access.View = moduleapi.RoleAdmin
		return fakeModule{man: man}
	}
	h, err := newListed(Config{Log: quiet, Modules: []moduleapi.Module{withCap("on"), withCap("off")},
		Getenv: env(map[string]string{unlisted: "off"})})
	if err != nil {
		t.Fatal(err)
	}
	caps := &authz.Capabilities{}
	admin := roleService(authz.RoleAdmin, caps)
	h.Provision(ctx, Services{Authz: admin})
	for c, want := range map[moduleapi.Capability]bool{"on.export": true, "off.export": false} {
		if got := admin.Can(ctx, "a@example.com", c); got != want {
			t.Errorf("Can(%s) = %v, want %v", c, got, want)
		}
	}
	member := roleService(authz.RoleMember, caps)
	for p, want := range map[moduleapi.Permission]bool{"on.export": false, "on.view": false, "on.share": true, "off.share": false} {
		if got := member.Can(ctx, "a@example.com", p); got != want {
			t.Errorf("member Can(%s) = %v, want %v", p, got, want)
		}
	}
}

type fakeSealable struct {
	sealedCalls int
	failed      []string
	audited     int
}

func (f *fakeSealable) Seal(failed ...string) {
	f.sealedCalls++
	f.failed = append([]string(nil), failed...)
}

func (f *fakeSealable) AuditCredentials(*slog.Logger) { f.audited++ }

type fakeFanout struct {
	subs map[string][]func(string, []byte)
}

func (f *fakeFanout) Publish(topic, key string, payload []byte) {
	for _, fn := range f.subs[topic] {
		fn(key, payload)
	}
}

func (f *fakeFanout) Subscribe(topic string, fn func(string, []byte)) {
	if f.subs == nil {
		f.subs = map[string][]func(string, []byte){}
	}
	f.subs[topic] = append(f.subs[topic], fn)
}

// A module that fails during Mount withdraws its capabilities, non-shared offers, fanout
// callbacks, shared-service candidacy, and is passed to sealable services in Host.Seal().
func TestMountFailureCleansUpAndSealsAfterMount(t *testing.T) {
	ctx := context.Background()
	reg := &fakeSealable{}
	bus := &fakeFanout{}
	var failedFanoutCalls, okFanoutCalls atomic.Int32
	okDelivered := make(chan struct{}, 1)

	base := fakeModule{
		man: manifest("base", dash("/api/base")),
		provision: func(h moduleapi.Host) error {
			h.Services().Offer("base.registry", reg)
			h.Fanout().Subscribe("ev", func(string, []byte) {
				okFanoutCalls.Add(1)
				select {
				case okDelivered <- struct{}{}:
				default:
				}
			})
			return nil
		},
	}
	collidingMan := manifest("bad", dash("/api/taken"))
	collidingMan.Capabilities = []moduleapi.CapabilityRule{{Capability: "bad.run", MinRole: moduleapi.RoleAdmin}}
	colliding := fakeModule{
		man: collidingMan,
		provision: func(h moduleapi.Host) error {
			h.Services().Offer("bad.svc", hello{})
			h.Services().Offer(chatapi.MessengerService, bot{"bad"})
			h.Fanout().Subscribe("ev", func(string, []byte) { failedFanoutCalls.Add(1) })
			return nil
		},
	}
	backup := fakeModule{
		man: manifest("backup", dash("/api/backup")),
		provision: func(h moduleapi.Host) error {
			h.Services().Offer(chatapi.MessengerService, bot{"backup"})
			return nil
		},
	}

	h, err := newListed(Config{Modules: []moduleapi.Module{base, colliding, backup}, Log: quiet})
	if err != nil {
		t.Fatal(err)
	}
	caps := &authz.Capabilities{}
	admin := roleService(authz.RoleAdmin, caps)
	h.Provision(ctx, Services{Authz: admin, Fanout: bus})
	if reg.sealedCalls != 0 {
		t.Fatalf("sealable service sealed before Mount (%d calls)", reg.sealedCalls)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/api/taken", func(http.ResponseWriter, *http.Request) {})
	h.Mount(mux, Surfaces{Dashboard: pass, Agent: pass, Core: []string{"/api/taken"}})
	h.Seal() // idempotent

	if admin.Can(ctx, "a@example.com", "bad.run") {
		t.Error("mount-failed module capability still active")
	}
	if _, ok := h.Offered("bad.svc"); ok {
		t.Error("mount-failed module offer still present")
	}
	if m, ok := h.Offered(chatapi.MessengerService); !ok || m.(chatapi.Messenger).DirectMessage(ctx, "a@example.com", "hi").Error() != "backup" {
		t.Errorf("shared messenger = %v, %v; want surviving backup", m, ok)
	}
	if reg.sealedCalls != 1 || reg.audited != 1 || !slices.Equal(reg.failed, []string{"bad"}) {
		t.Fatalf("sealable = %+v, want 1 seal/audit with failed=[bad]", reg)
	}
	bus.Publish("bad/ev", "k", nil)
	bus.Publish("base/ev", "k", nil)
	select {
	case <-okDelivered:
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for async fanout delivery")
	}
	if failedFanoutCalls.Load() != 0 || okFanoutCalls.Load() != 1 {
		t.Errorf("fanout calls failed=%d ok=%d, want 0 and 1", failedFanoutCalls.Load(), okFanoutCalls.Load())
	}

	// Only shared offerer failing at Mount must not panic electShared.
	onlyShared := fakeModule{
		man: manifest("only", dash("/api/taken")),
		provision: func(h moduleapi.Host) error {
			h.Services().Offer(chatapi.MessengerService, bot{"only"})
			return nil
		},
	}
	h2, err := newListed(Config{Modules: []moduleapi.Module{onlyShared}, Log: quiet})
	if err != nil {
		t.Fatal(err)
	}
	h2.Provision(ctx, Services{Authz: moduletest.AllowAll{}})
	mux2 := http.NewServeMux()
	mux2.HandleFunc("/api/taken", func(http.ResponseWriter, *http.Request) {})
	h2.Mount(mux2, Surfaces{Dashboard: pass, Agent: pass, Core: []string{"/api/taken"}})
	if _, ok := h2.Offered(chatapi.MessengerService); ok {
		t.Error("failed sole shared offerer was elected")
	}
}

type onePerson struct{}

func (onePerson) SubjectByID(context.Context, string) (authz.Subject, error) {
	return authz.Subject{Email: "a@example.com"}, nil
}

// roleService is the policy with everyone bound by email to role.
func roleService(role string, caps *authz.Capabilities) authz.Service {
	holder := &authz.PolicyHolder{}
	holder.Store(authz.Compile(nil, nil, nil, []poseidonv1alpha1.PoseidonRoleBinding{{ObjectMeta: metav1.ObjectMeta{Name: role},
		Spec: poseidonv1alpha1.PoseidonRoleBindingSpec{RoleRef: role, Subjects: []poseidonv1alpha1.Subject{{Kind: poseidonv1alpha1.SubjectUser, Name: "a@example.com"}}}}}))
	return authz.Service{Subjects: onePerson{}, Capabilities: caps, Bindings: holder}
}

func TestCrossOriginPOSTRequiresOwnedLiteralRoute(t *testing.T) {
	man := manifest("capture", moduleapi.Paths{Dashboard: []string{"/api/input"}})
	man.CrossOriginPOST = []string{"/api/input/save", "/api/input/{id}", "/api/core"}
	capture := fakeModule{man: man, provision: func(h moduleapi.Host) error {
		h.Dashboard().HandleFunc("POST /api/input/save", echoViewer)
		h.Dashboard().HandleFunc("POST /api/input/{id}", echoViewer)
		return nil
	}}
	for _, tc := range []struct {
		name, method, path string
		disabled, failed   bool
		want               int
	}{
		{"owned POST", "POST", "/api/input/save", false, false, 200},
		{"other method", "PUT", "/api/input/save", false, false, 403},
		{"wildcard", "POST", "/api/input/other", false, false, 403},
		{"unowned", "POST", "/api/core", false, false, 403},
		{"disabled", "POST", "/api/input/save", true, false, 403},
		{"failed after registration", "POST", "/api/input/save", false, true, 403},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mod := capture
			vars := map[string]string{}
			if tc.disabled {
				vars[unlisted] = man.ID
			}
			if tc.failed {
				mod.provision = func(h moduleapi.Host) error {
					if err := capture.provision(h); err != nil {
						return err
					}
					return errors.New("unavailable")
				}
			}
			host, mux, _ := boot(t, vars, mod)
			csrf := http.NewCrossOriginProtection()
			host.AllowCrossOriginPosts(csrf)
			w := serve(csrf.Handler(mux), tc.method, tc.path, map[string]string{"Sec-Fetch-Site": "cross-site"})
			if w.Code != tc.want {
				t.Errorf("%s %s: got %d want %d", tc.method, tc.path, w.Code, tc.want)
			}
		})
	}
}

// A gated route answers a shared vessel 403 before its handler unless the policy allows it; its neighbour serves.
func TestTheGatewayGatesSharedRoutesBeforeTheHandler(t *testing.T) {
	man := manifest("tok", moduleapi.Paths{Agent: []string{"/agent/tok"}, Dashboard: []string{"/api/tok"}})
	man.Shared.Capabilities = []moduleapi.SharedCapability{{Name: "mint", Title: "Mint"}}
	man.Shared.Gated = map[string]string{"GET /agent/tok/mint": "mint"}
	m := fakeModule{man: man, provision: func(h moduleapi.Host) error {
		h.Agent().Handle("GET /agent/tok/mint", http.HandlerFunc(echoViewer), moduleapi.Quiet("test"))
		h.Agent().Handle("GET /agent/tok/list", http.HandlerFunc(echoViewer), moduleapi.Quiet("test"))
		return nil
	}}
	h, err := newListed(Config{Modules: []moduleapi.Module{m}, Log: quiet})
	if err != nil {
		t.Fatal(err)
	}
	h.Provision(context.Background(), Services{Authz: moduletest.AllowAll{}})
	for _, tc := range []struct {
		policy *sharedpolicy.Policy
		path   string
		code   int
	}{
		{sharedpolicy.ForTestShared("splits"), "/agent/tok/mint", http.StatusForbidden},
		{nil, "/agent/tok/mint", http.StatusForbidden},
		{sharedpolicy.Private(), "/agent/tok/mint", http.StatusOK},
		{sharedpolicy.ForTestShared(), "/agent/tok/list", http.StatusOK},
		{sharedpolicy.ForTestShared("module:tok.mint"), "/agent/tok/mint", http.StatusOK},
	} {
		mux := http.NewServeMux()
		h.Mount(mux, Surfaces{Dashboard: pass, Agent: func(next http.Handler) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				ctx := agentapi.WithVessel(r.Context(), &poseidonv1alpha1.Vessel{ObjectMeta: metav1.ObjectMeta{Name: "ves-a"}})
				if tc.policy != nil {
					ctx = agentapi.WithSharedPolicy(ctx, tc.policy)
				}
				next.ServeHTTP(w, r.WithContext(ctx))
			})
		}})
		if w := serve(mux, http.MethodGet, tc.path, nil); w.Code != tc.code {
			t.Errorf("%s with %v = %d %s, want %d", tc.path, tc.policy, w.Code, w.Body, tc.code)
		}
	}
}

func TestSharedCapabilitiesListEnabledModules(t *testing.T) {
	on := manifest("tok", moduleapi.Paths{Agent: []string{"/agent/tok"}, Dashboard: []string{"/api/tok"}})
	on.Shared.Capabilities = []moduleapi.SharedCapability{{Name: "mint", Title: "Mint tokens"}}
	off := manifest("off", moduleapi.Paths{Agent: []string{"/agent/off"}, Dashboard: []string{"/api/off"}})
	off.Shared.Capabilities = []moduleapi.SharedCapability{{Name: "mint", Title: "Off"}}
	h, err := newListed(Config{Modules: []moduleapi.Module{fakeModule{man: on}, fakeModule{man: off}}, Log: quiet,
		Getenv: env(map[string]string{unlisted: "off"})})
	if err != nil {
		t.Fatal(err)
	}
	got := h.SharedCapabilities()
	if len(got) != 1 || got[0].Key != "module:tok.mint" || got[0].Module != "tok" || got[0].Title != "Mint tokens" {
		t.Errorf("SharedCapabilities = %+v", got)
	}
}

// Every dashboard, page and agent route needs "<id>.view", or instead the permission Access.Routes names for it;
// the agent surface checks the vessel's owner.
func TestRoutesRequireTheirPermission(t *testing.T) {
	man := manifest("crm", moduleapi.Paths{Dashboard: []string{"/api/crm"}, Agent: []string{"/agent/crm"}})
	man.Permissions = []moduleapi.PermissionRule{{Permission: "crm.edit", Title: "Edit", DefaultRole: moduleapi.RoleMember}}
	man.Access.Routes = map[string]moduleapi.Permission{"POST /api/crm/people": "crm.edit"}
	crm := fakeModule{man: man, provision: func(h moduleapi.Host) error {
		h.Dashboard().HandleFunc("GET /api/crm/people", echoViewer)
		h.Dashboard().HandleFunc("POST /api/crm/people", echoViewer)
		h.Page().HandleFunc("GET /api/crm/export", echoViewer)
		h.Agent().Handle("GET /agent/crm/people", http.HandlerFunc(echoViewer), moduleapi.Quiet("test"))
		return nil
	}}
	h, err := newListed(Config{Modules: []moduleapi.Module{crm}, Log: quiet})
	if err != nil {
		t.Fatal(err)
	}
	h.Provision(context.Background(), Services{Authz: moduletest.Authz{Deny: map[string][]moduleapi.Capability{
		"nobody": {"crm.view", "crm.edit"}, "viewer": {"crm.edit"}, "editor": {"crm.view"}}}})
	mux := http.NewServeMux()
	signIn := func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			u := r.Header.Get("X-User")
			next.ServeHTTP(w, r.WithContext(auth.WithUser(r.Context(), &auth.User{ID: u, Email: u + "@example.com"})))
		})
	}
	h.Mount(mux, Surfaces{
		Dashboard: signIn,
		Page:      signIn,
		Agent: func(next http.Handler) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				v := &poseidonv1alpha1.Vessel{ObjectMeta: metav1.ObjectMeta{Name: "ves-1"},
					Spec: poseidonv1alpha1.VesselSpec{OwnerID: r.Header.Get("X-User")}}
				next.ServeHTTP(w, r.WithContext(agentapi.WithVessel(r.Context(), v)))
			})
		},
		Notes: &agentapi.ActionNotes{},
	})
	for _, tc := range []struct {
		method, path, who string
		want              int
	}{
		{"GET", "/api/crm/people", "nobody", http.StatusForbidden},
		{"GET", "/api/crm/people", "viewer", http.StatusOK},
		{"POST", "/api/crm/people", "viewer", http.StatusForbidden},
		{"POST", "/api/crm/people", "editor", http.StatusOK},
		{"GET", "/api/crm/export", "nobody", http.StatusForbidden},
		{"GET", "/api/crm/export", "viewer", http.StatusOK},
		{"GET", "/agent/crm/people", "viewer", http.StatusOK},
		{"GET", "/agent/crm/people", "nobody", http.StatusForbidden},
	} {
		if w := serve(mux, tc.method, tc.path, map[string]string{"X-User": tc.who}); w.Code != tc.want {
			t.Errorf("%s %s as %s = %d %s, want %d", tc.method, tc.path, tc.who, w.Code, w.Body, tc.want)
		}
	}
}

// An Access.Routes entry for a pattern the module never registers fails the module.
func TestAccessRoutesNameRegisteredPatterns(t *testing.T) {
	man := manifest("crm", dash("/api/crm"))
	man.Access.Routes = map[string]moduleapi.Permission{"GET /api/crm/typo": "crm.view"}
	crm := fakeModule{man: man, provision: func(h moduleapi.Host) error {
		h.Dashboard().HandleFunc("GET /api/crm/people", echoViewer)
		return nil
	}}
	h, _, _ := boot(t, nil, crm)
	if got := h.FailedIDs(); !slices.Equal(got, []string{"crm"}) {
		t.Fatalf("failed modules = %v, want [crm]", got)
	}
}

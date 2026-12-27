// Package moduletest is a moduleapi.Host for module tests: it records what a module
// registers, serves those routes with a chosen Viewer, records the chat notes they
// would post, and opens the test database with the module's schema migrated.
package moduletest

import (
	"bytes"
	"context"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/RapidataAI/poseidon-core/gateway/testdb"
	"github.com/RapidataAI/poseidon-core/pkg/chatapi"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
	"github.com/RapidataAI/poseidon-core/pkg/obs"
	"github.com/RapidataAI/poseidon-core/pkg/sharedpolicy"
)

// DatabaseURLEnv names the test database; DB-backed tests skip without it.
const DatabaseURLEnv = testdb.EnvDatabaseURL

// Route is one registration a module made.
type Route struct {
	Surface moduleapi.Surface
	Pattern string
	Note    moduleapi.Note
}

// PostedNote is a chat note a route posted, through its Describer or PostNote, under the
// route's registered Pattern. SessionKey is the chat PostNote named; "" means the request's own.
type PostedNote struct {
	Pattern    string
	SessionKey string
	Text       string
	Action     moduleapi.ChatAction
}

// Host implements moduleapi.Host for one module.
type Host struct {
	t        testing.TB
	manifest moduleapi.Manifest
	pool     *pgxpool.Pool
	env      map[string]string
	enabled  map[string]bool
	mux      *http.ServeMux
	spawner  moduleapi.Spawner
	authz    moduleapi.Authz
	users    moduleapi.Users
	msgr     chatapi.Messenger
	// Tracked work and sessions: the services behind Work() and Sessions(), and what
	// the module registered on them.
	workPoint moduleapi.WorkPoint
	sessions  moduleapi.SessionPoint
	person    moduleapi.PersonPoint
	work      workRecorder
	// VCS events and cluster access.
	vcs vcsArea
	// KeySend answers Agents().Send in place of core's key store; nil answers ErrNoCredentials.
	KeySend func(kind string, req *http.Request) (*http.Response, error)

	mu     sync.Mutex
	sealed bool // after New's Provision, as the gateway seals a module
	saved  map[string]string
	// provisioning holds while New provisions the module: an editable setting read then would never change.
	provisioning bool
	routes       []Route
	notes        []PostedNote
	workers      map[string]func(context.Context)
	// Inbox and chats.
	inbox     []moduleapi.InboxSource
	nav       []moduleapi.NavigationSource
	kinds     []string
	relays    map[string]func(string) bool
	chatNotes []ChatNote
	injected  []Injection
	shares    []ChatShare
	archived  []map[string]time.Duration
	surfaced  []string
	unread    []UnreadMark
	done      []DoneMark
	chatList  chatRecorder
	forks     forkRecorder
	// platform: the credentials, sidecar and host-routing fakes (platform.go).
	platform platformFakes
	// creds: the person-credential keys and credential-status overlays (credentials.go).
	creds credentialsArea
	// provider is the VCSProvider fake (vcsprovider.go).
	provider *VCSProvider
	// conversations is the service behind Conversations() (conversations.go).
	conversations moduleapi.ConversationPoint
	// agentKeys are the keys hooks the module registered (agents.go).
	agentKeys []moduleapi.AgentKeys
	// agentMounts and agentReports are its mounts and reports hooks (agents.go).
	agentMounts  []moduleapi.AgentMounts
	agentReports []moduleapi.AgentReports
	// otherHarnesses are what WithHarness described.
	otherHarnesses []moduleapi.Harness
	// services are what WithService offers to Use; offered what the module offered (services.go).
	services, offered map[string]any
	// channel is the source and channel the module claimed (channels.go).
	channel *claimedChannel
	// inbound is the service behind Inbound() (inbound.go).
	inbound moduleapi.InboundPoint
}

// Option configures a Host.
type Option func(*Host)

// WithDB hands the module pool as Host.DB.
func WithDB(pool *pgxpool.Pool) Option { return func(h *Host) { h.pool = pool } }

// WithEnv sets one variable Host.Settings and Host.Getenv read.
func WithEnv(key, value string) Option { return func(h *Host) { h.env[key] = value } }

// WithSpawner replaces the default *Spawner fake, which runs within on the WithDB pool.
func WithSpawner(s moduleapi.Spawner) Option { return func(h *Host) { h.spawner = s } }

// WithAuthz replaces the default policy, which allows everything (AllowAll).
func WithAuthz(a moduleapi.Authz) Option { return func(h *Host) { h.authz = a } }

// WithUsers replaces the default people: the test database's users table with WithDB,
// else an in-memory MemUsers.
func WithUsers(u moduleapi.Users) Option { return func(h *Host) { h.users = u } }

// WithMessenger replaces the default *Messenger fake, offered as the shared chat Messenger,
// which records and delivers nothing.
func WithMessenger(m chatapi.Messenger) Option { return func(h *Host) { h.msgr = m } }

// NewHost builds a Host for m without provisioning it.
func NewHost(t testing.TB, m moduleapi.Manifest, opts ...Option) *Host {
	t.Helper()
	if err := m.Validate(); err != nil {
		t.Fatal(err)
	}
	h := &Host{
		t: t, manifest: m, mux: http.NewServeMux(),
		env: map[string]string{}, enabled: map[string]bool{m.ID: true},
		workers: map[string]func(context.Context){}, relays: map[string]func(string) bool{},
	}
	for _, o := range opts {
		o(h)
	}
	if h.spawner == nil {
		h.spawner = &Spawner{DB: h.pool}
	}
	if h.authz == nil {
		h.authz = AllowAll{}
	}
	if preset, ok := h.services[chatapi.MessengerService].(chatapi.Messenger); ok && h.msgr == nil {
		h.msgr = preset
	}
	if h.msgr == nil {
		h.msgr = &Messenger{}
	}
	if _, ok := h.services[chatapi.MessengerService]; !ok {
		WithService(chatapi.MessengerService, h.msgr)(h)
	}
	if h.inbound == nil {
		h.inbound = &Inbound{}
	}
	if h.workPoint == nil {
		h.workPoint = &Work{}
	}
	if h.sessions == nil {
		h.sessions = &Sessions{}
	}
	if h.conversations == nil {
		h.conversations = &Conversations{DB: h.pool}
	}
	if h.users == nil && h.pool != nil {
		h.users = dbUsers{h.pool}
	} else if h.users == nil {
		h.users = &MemUsers{}
	}
	return h
}

// New builds a Host for m and provisions m on it, failing the test on an error.
func New(t testing.TB, m moduleapi.Module, opts ...Option) *Host {
	t.Helper()
	h := NewHost(t, m.Manifest(), opts...)
	if err := h.manifest.CheckSettings(func(k string) string { return h.env[k] }); err != nil {
		t.Fatalf("provision %s: %v", h.manifest.ID, err)
	}
	h.provisioning = true
	if err := m.Provision(context.Background(), h); err != nil {
		t.Fatalf("provision %s: %v", h.manifest.ID, err)
	}
	h.mu.Lock()
	h.sealed, h.provisioning = true, false
	h.mu.Unlock()
	return h
}

// Logger implements moduleapi.Host.
func (h *Host) Logger() *slog.Logger { return slog.Default().With("module", h.manifest.ID) }

// DB implements moduleapi.Host.
func (h *Host) DB() *pgxpool.Pool { return h.pool }

// useSeam fails the test on a use the module's manifest does not declare, which the gateway only logs.
func (h *Host) useSeam(s moduleapi.Seam) {
	if err := h.manifest.CheckSeam(s); err != nil {
		h.t.Error(err)
	}
}

// Settings implements moduleapi.Host; a read the manifest does not declare, or an editable setting read in
// Provision, fails the test.
func (h *Host) Settings() moduleapi.Settings { return h.snapshot() }

// Getenv implements moduleapi.Host, as Settings does.
func (h *Host) Getenv(key string) string { return h.snapshot().Getenv(key) }

func (h *Host) snapshot() *moduleapi.DeclaredSettings {
	h.mu.Lock()
	provisioning, saved := h.provisioning, maps.Clone(h.saved)
	h.mu.Unlock()
	return moduleapi.NewSettings(moduleapi.SettingsSource{Manifest: h.manifest,
		Getenv: func(k string) string { return h.env[k] }, Saved: func() map[string]string { return saved },
		Provisioning: func() bool { return provisioning }, Report: func(_ string, err error) { h.t.Error(err) }})
}

// SaveSetting saves text for an editable setting, as a person does in Settings › Modules: the next
// Settings() sees it. Text the page would refuse fails the test.
func (h *Host) SaveSetting(env, text string) {
	h.t.Helper()
	i := slices.IndexFunc(h.manifest.Settings, func(s moduleapi.Setting) bool { return s.Env == env && s.Editable })
	if i < 0 {
		h.t.Fatalf("%s declares no editable setting %s", h.manifest.ID, env)
	}
	if err := h.manifest.Settings[i].CheckSaved(text); err != nil {
		h.t.Fatal(err)
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.saved == nil {
		h.saved = map[string]string{}
	}
	h.saved[env] = text
}

// ResetSetting removes what SaveSetting saved.
func (h *Host) ResetSetting(env string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	delete(h.saved, env)
}

// Metrics implements moduleapi.Host; nil, which every instrument accepts.
func (h *Host) Metrics() moduleapi.Metrics { return (*obs.GatewayMetrics)(nil) }

// Enabled implements moduleapi.Host.
func (h *Host) Enabled(id string) bool { return h.enabled[id] }

// Spawner implements moduleapi.Host.
func (h *Host) Spawner() moduleapi.Spawner { return h.spawner }

// Spawns returns the requests the default Spawner fake recorded; nil under WithSpawner.
func (h *Host) Spawns() []moduleapi.SpawnRequest {
	if s, ok := h.spawner.(*Spawner); ok {
		return s.Requests()
	}
	return nil
}

// Authz implements moduleapi.Host.
func (h *Host) Authz() moduleapi.Authz { return h.authz }

// Users implements moduleapi.Host.
func (h *Host) Users() moduleapi.Users { return h.users }

// Messages returns what the host's *Messenger fake recorded; nil for any other Messenger.
func (h *Host) Messages() []Message {
	if m, ok := h.msgr.(*Messenger); ok {
		return m.Sent()
	}
	return nil
}

// Dashboard implements moduleapi.Host.
func (h *Host) Dashboard() moduleapi.Router { return router{h, moduleapi.SurfaceDashboard} }

// Webhook implements moduleapi.Host.
func (h *Host) Webhook() moduleapi.Router { return router{h, moduleapi.SurfaceWebhook} }

// Agent implements moduleapi.Host.
func (h *Host) Agent() moduleapi.AgentRouter { return agentRouter{h} }

// Page implements moduleapi.Host; its routes serve with the Viewer a test passes, as the others do.
func (h *Host) Page() moduleapi.Router { return router{h, moduleapi.SurfacePage} }

// Worker implements moduleapi.Host; the loop runs only when a test calls RunWorker.
func (h *Host) Worker(name string, run func(ctx context.Context)) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if _, dup := h.workers[name]; dup || run == nil || h.sealed {
		panic("moduletest: worker " + name + " registered twice, without a function or outside Provision")
	}
	h.workers[name] = run
}

// Workers returns the names of the registered workers, sorted.
func (h *Host) Workers() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Sorted(maps.Keys(h.workers))
}

// RunWorker runs the named worker until ctx ends.
func (h *Host) RunWorker(ctx context.Context, name string) {
	h.mu.Lock()
	run := h.workers[name]
	h.mu.Unlock()
	if run == nil {
		h.t.Fatalf("no worker %q", name)
	}
	run(ctx)
}

// Routes returns every registration, in order.
func (h *Host) Routes() []Route {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]Route(nil), h.routes...)
}

// Notes returns the chat notes posted so far.
func (h *Host) Notes() []PostedNote {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]PostedNote(nil), h.notes...)
}

// Handler serves the registered routes as v (nil: nobody signed in).
func (h *Host) Handler(v *moduleapi.Viewer) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if h.byHost(w, r) {
			return
		}
		if v != nil {
			viewer := *v
			if viewer.Surface == moduleapi.SurfaceAgent && viewer.SharedPolicy == nil {
				viewer.SharedPolicy = sharedpolicy.Private()
			}
			r = r.WithContext(moduleapi.WithViewer(r.Context(), viewer))
		}
		h.mux.ServeHTTP(w, r)
	})
}

// Do serves one request as v and returns the recorded response.
func (h *Host) Do(v *moduleapi.Viewer, method, target, body string) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	h.Handler(v).ServeHTTP(rec, httptest.NewRequest(method, target, strings.NewReader(body)))
	return rec
}

func (h *Host) add(s moduleapi.Surface, pattern string, handler http.Handler, note moduleapi.Note) {
	if err := h.manifest.CheckRoute(s, pattern); err != nil {
		panic(err)
	}
	if s == moduleapi.SurfaceAgent {
		if err := note.Validate(); err != nil {
			panic("moduletest: " + pattern + ": " + err.Error())
		}
		if d := note.Describer(); d != nil {
			handler = h.noted(pattern, d, handler)
		}
		handler = h.manifest.GateShared(pattern, handler)
	}
	handler = h.manifest.RequirePermission(s, pattern, h.authz, handler)
	h.mu.Lock()
	sealed := h.sealed
	h.routes = append(h.routes, Route{Surface: s, Pattern: pattern, Note: note})
	h.mu.Unlock()
	if sealed {
		panic("moduletest: " + pattern + " registered outside Provision; the gateway refuses it")
	}
	h.mux.Handle(pattern, handler)
}

func (h *Host) post(pattern, sessionKey, text string, a moduleapi.ChatAction) {
	h.mustClaim(a.Kind)
	h.mu.Lock()
	defer h.mu.Unlock()
	h.notes = append(h.notes, PostedNote{Pattern: pattern, SessionKey: sessionKey, Text: text, Action: a})
}

// noted mirrors the gateway: a successful non-GET call runs the describer.
func (h *Host) noted(pattern string, d moduleapi.Describer, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet || r.Method == http.MethodHead {
			next.ServeHTTP(w, r)
			return
		}
		body, _ := io.ReadAll(r.Body)
		r.Body = io.NopCloser(bytes.NewReader(body))
		rec := &capture{ResponseWriter: w, status: http.StatusOK}
		next.ServeHTTP(rec, r)
		if rec.status < 200 || rec.status >= 300 {
			return
		}
		call := moduleapi.AgentCall{Method: r.Method, Path: r.URL.Path, Query: r.URL.Query(), Body: body, Resp: rec.body.Bytes()}
		if text, a, ok := d(call); ok {
			h.post(pattern, "", text, a)
		}
	})
}

type capture struct {
	http.ResponseWriter
	status int
	body   bytes.Buffer
}

func (c *capture) WriteHeader(code int) {
	c.status = code
	c.ResponseWriter.WriteHeader(code)
}

func (c *capture) Write(b []byte) (int, error) {
	c.body.Write(b)
	return c.ResponseWriter.Write(b)
}

type router struct {
	h *Host
	s moduleapi.Surface
}

func (r router) Handle(pattern string, handler http.Handler) {
	r.h.add(r.s, pattern, handler, moduleapi.Note{})
}

func (r router) HandleFunc(pattern string, f func(http.ResponseWriter, *http.Request)) {
	r.Handle(pattern, http.HandlerFunc(f))
}

type agentRouter struct{ h *Host }

func (a agentRouter) Handle(pattern string, handler http.Handler, note moduleapi.Note) {
	a.h.add(moduleapi.SurfaceAgent, pattern, handler, note)
}

func (a agentRouter) PostNote(r *http.Request, sessionKey, note string, action moduleapi.ChatAction) {
	pattern := r.Pattern
	if pattern == "" {
		pattern = r.URL.Path
	}
	a.h.post(pattern, sessionKey, note, action)
}

// Database opens POSEIDON_TEST_DATABASE_URL with core's and mods' migrations applied
// once per (URL, module schemas). Callers must not close the returned pool. It skips the
// test when the variable is unset.
func Database(t testing.TB, mods ...moduleapi.Module) *pgxpool.Pool {
	t.Helper()
	url := os.Getenv(DatabaseURLEnv)
	if url == "" {
		t.Skip(DatabaseURLEnv + " not set; skipping live-DB test")
	}
	t.Setenv(DatabaseURLEnv, url)
	pool, err := testdb.SharedPool(url, manifests(mods)...)
	if err != nil {
		t.Fatalf("open test database: %v", err)
	}
	return pool
}

// Migrate runs mods' migrations against the test database again, as a second boot would.
func Migrate(t testing.TB, mods ...moduleapi.Module) {
	t.Helper()
	open(t, mods).Close()
}

func open(t testing.TB, mods []moduleapi.Module) *pgxpool.Pool {
	t.Helper()
	url := os.Getenv(DatabaseURLEnv)
	if url == "" {
		t.Skip(DatabaseURLEnv + " not set; skipping live-DB test")
	}
	pool, err := testdb.Open(context.Background(), url, manifests(mods)...)
	if err != nil {
		t.Fatalf("open test database: %v", err)
	}
	return pool
}

func manifests(mods []moduleapi.Module) []moduleapi.Manifest {
	out := make([]moduleapi.Manifest, len(mods))
	for i, m := range mods {
		out[i] = m.Manifest()
	}
	return out
}

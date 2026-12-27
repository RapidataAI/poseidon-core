// Package servertest boots feature modules on the real module host next to every route core
// registers, so a module list's tests catch what a booting gateway would.
package servertest

import (
	"bytes"
	"context"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"
	"github.com/RapidataAI/poseidon-core/gateway/internal/agentapi"
	"github.com/RapidataAI/poseidon-core/gateway/internal/agents"
	"github.com/RapidataAI/poseidon-core/gateway/internal/auth"
	"github.com/RapidataAI/poseidon-core/gateway/internal/authz"
	"github.com/RapidataAI/poseidon-core/gateway/internal/authz/authztest"
	"github.com/RapidataAI/poseidon-core/gateway/internal/chatstore"
	"github.com/RapidataAI/poseidon-core/gateway/internal/db"
	"github.com/RapidataAI/poseidon-core/gateway/internal/db/dbtest"
	"github.com/RapidataAI/poseidon-core/gateway/internal/hostroute"
	"github.com/RapidataAI/poseidon-core/gateway/internal/modhost"
	"github.com/RapidataAI/poseidon-core/gateway/internal/productitems"
	"github.com/RapidataAI/poseidon-core/gateway/internal/spawn"
	"github.com/RapidataAI/poseidon-core/gateway/internal/usercreds"
	"github.com/RapidataAI/poseidon-core/gateway/internal/vessel"
	"github.com/RapidataAI/poseidon-core/gateway/internal/web"
	"github.com/RapidataAI/poseidon-core/pkg/k8stest"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
	"github.com/RapidataAI/poseidon-core/pkg/sharedpolicy"
	"github.com/RapidataAI/poseidon-core/pkg/vcsbus"
)

// SessionHeader names the chat an agent call writes its note into.
const SessionHeader = agentapi.SessionHeader

// EmailHeader names the person a request is signed in as on the dashboard surface.
const EmailHeader = "X-Test-Email"

// Unlisted is a test-only env key: the comma-separated ids Env leaves out of ENABLED.
const Unlisted = "test.unlisted"

// Env reads env, with ENABLED listing mods but the Unlisted ones, as a deployment's values
// do, unless env sets ENABLED itself.
func Env(env map[string]string, mods ...moduleapi.Module) func(string) string {
	off := strings.Split(env[Unlisted], ",")
	ids := make([]string, 0, len(mods))
	for _, m := range mods {
		if id := m.Manifest().ID; !slices.Contains(off, id) {
			ids = append(ids, id)
		}
	}
	return func(k string) string {
		if v := env[k]; k != modhost.EnvEnabled || v != "" {
			return v
		}
		return strings.Join(ids, ",")
	}
}

// Config is one boot of the module host.
type Config struct {
	Modules []moduleapi.Module
	Env     map[string]string // read through Env(Env, Modules...)
	// Core, when set, is the database the modules' schemas migrate on and sign-ins become users of.
	Core     *Core
	Services Services
	// Surfaces' nil Dashboard signs in EmailHeader's person, nil Agent is vessel session-x, nil
	// Notes posts nothing.
	Surfaces Surfaces
}

// Services are the core services a boot hands the modules; a nil one answers as Run's does without it.
type Services struct {
	Spawner           moduleapi.Spawner
	Authz             moduleapi.Authz
	Users             moduleapi.Users
	Agents            *Agents
	Inbox             *Inbox
	Chats             *ChatPoint
	ChatAuthors       moduleapi.ChatAuthors
	VCS               *vcsbus.Bus
	Cluster           moduleapi.Cluster
	Vessels           *VesselHooks
	Runners           moduleapi.Runners
	PersonCredentials func(prefix string, legacyKeys ...string) moduleapi.PersonCredentials
}

// Surfaces authenticate each surface's requests and record the chat notes agent routes post.
type Surfaces struct {
	Dashboard, Agent func(http.Handler) http.Handler
	// Page signs a browser navigation in; nil uses Dashboard.
	Page  func(http.Handler) http.Handler
	Notes *Notes
}

// hostServices is svc as the module host takes it.
func hostServices(svc Services) modhost.Services {
	out := modhost.Services{Spawner: svc.Spawner, Authz: svc.Authz, Users: svc.Users, ChatAuthors: svc.ChatAuthors,
		VCS: svc.VCS, Cluster: svc.Cluster, Runners: svc.Runners, PersonCredentials: svc.PersonCredentials}
	if svc.Agents != nil {
		out.Agents = svc.Agents.r
	}
	if svc.Inbox != nil {
		out.Inbox = svc.Inbox.r
	}
	if svc.Chats != nil {
		out.Chats = svc.Chats.p
	}
	if svc.Vessels != nil {
		out.Vessels = svc.Vessels.h
	}
	return out
}

// Gateway is core's routes with cfg's modules mounted after them, as Run mounts them.
type Gateway struct {
	*http.ServeMux
	host *modhost.Host
}

// RunningIDs are the modules that provisioned and mounted.
func (g *Gateway) RunningIDs() []string { return g.host.RunningIDs() }

// FailedIDs are the enabled modules that failed to migrate, provision or mount.
func (g *Gateway) FailedIDs() []string { return g.host.FailedIDs() }

// StartWorkers starts the modules' workers until ctx is done, as Run does; the func waits for them to stop.
func (g *Gateway) StartWorkers(ctx context.Context) func() { return g.host.StartWorkers(ctx) }

// AllowCrossOriginPosts exempts the modules' Manifest.CrossOriginPOST paths from p, as Run does.
func (g *Gateway) AllowCrossOriginPosts(p *http.CrossOriginProtection) {
	g.host.AllowCrossOriginPosts(p)
}

// Mount boots cfg's modules on the real host and mounts them next to every core route, on an
// empty fake cluster unless cfg.Services names one, as Run always does. Core's
// Spawner in cfg.Services spawns on the modules' agents, as Run wires it (spawnOnModuleAgents).
func Mount(t testing.TB, cfg Config) *Gateway {
	t.Helper()
	getenv := Env(cfg.Env, cfg.Modules...)
	var database *db.DB
	if cfg.Core != nil {
		database = cfg.Core.db
	}
	host, err := modhost.New(modhost.Config{Modules: cfg.Modules, Getenv: getenv,
		Log: slog.New(slog.NewTextHandler(io.Discard, nil)), DB: database,
		Misuse: func(_ string, err error) { t.Error(err) }})
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Core != nil {
		cfg.Core.creds.WithKinds(host.CredentialKinds()...)
	}
	host.Migrate(context.Background())
	if cfg.Services.Cluster == nil {
		cfg.Services.Cluster = Cluster(k8stest.NewClient(), "poseidon")
	}
	if cfg.Services.Authz == nil {
		cfg.Services.Authz = defaultPolicy(database)
	}
	svc := hostServices(cfg.Services)
	spawnOnModuleAgents(&svc, cfg.Modules, getenv)
	host.Provision(context.Background(), svc)
	s := modhost.Surfaces{Dashboard: cfg.Surfaces.Dashboard, Agent: cfg.Surfaces.Agent, Page: cfg.Surfaces.Page,
		Notes: &agentapi.ActionNotes{}}
	if s.Dashboard == nil {
		s.Dashboard = signedInAs(database)
	}
	if s.Agent == nil {
		s.Agent = AgentAs(&poseidonv1alpha1.Vessel{ObjectMeta: metav1.ObjectMeta{Name: "session-x"}})
	}
	if cfg.Surfaces.Notes != nil {
		s.Notes = &agentapi.ActionNotes{Chats: noteRecorder{cfg.Surfaces.Notes}}
	}
	mux := http.NewServeMux()
	s.Core, s.Reserved, s.Open = registerCorePatterns(t, mux), hostroute.ReservedGatewayPaths(), web.OpenSubtrees()
	host.Mount(mux, s)
	return &Gateway{ServeMux: mux, host: host}
}

// Do serves one request signed in as email ("" for none) and returns its response.
func Do(h http.Handler, method, path, email string, body []byte) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, bytes.NewReader(body))
	if email != "" {
		req.Header.Set(EmailHeader, email)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

// signedInAs signs in the EmailHeader's person, a users row on database (made when missing) or,
// without one, a stand-in id derived from the email.
func signedInAs(database *db.DB) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if email := r.Header.Get(EmailHeader); email != "" {
				u := &auth.User{Sub: "auth0|" + email, ID: "u-" + strings.ToLower(email), Email: email, Name: "Test User"}
				if database != nil {
					id, err := chatstore.New(database).EnsureUser(r.Context(), email, u.Name)
					if err != nil {
						http.Error(w, err.Error(), http.StatusInternalServerError)
						return
					}
					u.ID = id
				}
				r = r.WithContext(auth.WithUser(r.Context(), u))
			}
			next.ServeHTTP(w, r)
		})
	}
}

// AgentAs authenticates every agent call as v.
func AgentAs(v *poseidonv1alpha1.Vessel) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			ctx := agentapi.WithVessel(r.Context(), v)
			if sharedpolicy.FromContext(ctx) == nil {
				ctx = agentapi.WithSharedPolicy(ctx, sharedpolicy.Private())
			}
			next.ServeHTTP(w, r.WithContext(ctx))
		})
	}
}

// Cluster is the cluster modules reach: k8s, with sessions in namespace.
func Cluster(k8s client.Client, namespace string) moduleapi.Cluster {
	return vessel.Cluster{Router: &vessel.Router{K8s: k8s, Namespace: namespace}}
}

// Notes records "kind ref" for every chat note the agent routes post.
type Notes struct {
	mu    sync.Mutex
	kinds []string
}

type noteRecorder struct{ n *Notes }

func (r noteRecorder) AppendAction(_ context.Context, _, _, _ string, a chatstore.MsgAction) error {
	r.n.mu.Lock()
	defer r.n.mu.Unlock()
	r.n.kinds = append(r.n.kinds, a.Kind+" "+a.Ref)
	return nil
}

// Kinds returns the notes posted so far.
func (n *Notes) Kinds() []string {
	n.mu.Lock()
	defer n.mu.Unlock()
	return slices.Clone(n.kinds)
}

// Core is core's database with the Spawner, its agent registry, Authz, Users and PersonCredentials
// Run provisions over it, and people's credentials on a fake cluster.
type Core struct {
	Pool     *pgxpool.Pool
	Services Services
	db       *db.DB
	chats    *chatstore.Store
	creds    *usercreds.Store
	people   *authztest.People
}

// defaultPolicy is the gateway's policy over database's people, as production gives the host: modules' routes
// need their permissions, which every person holds as member (authztest.People). Without a database, nobody holds any.
func defaultPolicy(database *db.DB) authz.Service {
	if database == nil {
		return authz.Service{Capabilities: &authz.Capabilities{}}
	}
	return authztest.New(chatstore.New(database)).Service()
}

// OpenCore opens POSEIDON_TEST_DATABASE_URL with core's migrations, or skips t when it is unset.
func OpenCore(t testing.TB) *Core {
	t.Helper()
	database := dbtest.OpenDB(t)
	creds := usercreds.NewStore(k8stest.NewClient(), "poseidon")
	chats, items := chatstore.New(database), productitems.New(database)
	spawner, reg := spawn.New(database, creds, chats, items), agents.New()
	spawner.Agents = reg
	people := authztest.New(chats)
	return &Core{Pool: database.Pool, db: database, chats: chats, creds: creds, people: people, Services: Services{
		Spawner: spawner,
		Agents:  &Agents{r: reg},
		Authz:   people.Service(),
		Users:   chatstore.Users{Store: chats},
		PersonCredentials: func(prefix string, legacyKeys ...string) moduleapi.PersonCredentials {
			return creds.ModuleKeys(prefix).WithLegacyKeys(legacyKeys...)
		},
	}}
}

// SetRoles binds the person with email to exactly roles in Core's policy, making their users row when missing.
func (c *Core) SetRoles(ctx context.Context, email string, roles []string) error {
	if _, err := c.chats.EnsureUser(ctx, email, ""); err != nil {
		return err
	}
	c.people.SetRoles(email, roles...)
	return nil
}

// spawnOnModuleAgents shares core's Spawner's agent registry with the modules and, unless it has one,
// gives it a default harness (defaultHarnessOf).
func spawnOnModuleAgents(svc *modhost.Services, mods []moduleapi.Module, getenv func(string) string) {
	sp, ok := svc.Spawner.(*spawn.Service)
	if !ok {
		return
	}
	switch {
	case svc.Agents != nil:
		sp.Agents = svc.Agents
	case sp.Agents != nil:
		svc.Agents = sp.Agents
	default:
		svc.Agents = agents.New()
		sp.Agents = svc.Agents
	}
	if sp.DefaultHarness == "" {
		sp.DefaultHarness = defaultHarnessOf(mods, getenv)
	}
}

// defaultHarnessOf is POSEIDON_DEFAULT_HARNESS, else the first enabled module's first harness, as the
// chart defaults it.
func defaultHarnessOf(mods []moduleapi.Module, getenv func(string) string) poseidonv1alpha1.VesselHarness {
	if h := getenv("POSEIDON_DEFAULT_HARNESS"); h != "" {
		return poseidonv1alpha1.VesselHarness(h)
	}
	enabled := strings.Split(getenv(modhost.EnvEnabled), ",")
	for _, m := range mods {
		if man := m.Manifest(); slices.Contains(enabled, man.ID) && len(man.Agents.Harnesses) > 0 {
			return poseidonv1alpha1.VesselHarness(man.Agents.Harnesses[0])
		}
	}
	return ""
}

// registerCorePatterns registers every route pattern gateway/server spells out, the way Run
// does, so a module path that reaches a core route fails here rather than in a booting pod.
func registerCorePatterns(t testing.TB, mux *http.ServeMux) []string {
	t.Helper()
	_, self, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("servertest: no source path to find gateway/server in")
	}
	files, err := filepath.Glob(filepath.Join(filepath.Dir(self), "..", "*.go"))
	if err != nil || len(files) == 0 {
		t.Fatalf("servertest: no gateway/server sources next to %s (built with -trimpath?): %v", self, err)
	}
	spa := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "spa") })
	var patterns []string
	add := func(p string) {
		if !slices.Contains(patterns, p) {
			patterns = append(patterns, p)
			mux.Handle(p, spa)
		}
	}
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		parsed, err := parser.ParseFile(token.NewFileSet(), f, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		ast.Inspect(parsed, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok || len(call.Args) == 0 {
				return true
			}
			name := ""
			switch fn := call.Fun.(type) {
			case *ast.Ident:
				name = fn.Name
			case *ast.SelectorExpr:
				name = fn.Sel.Name
			}
			lit, ok := call.Args[0].(*ast.BasicLit)
			if !ok || lit.Kind != token.STRING || (name != "api" && name != "Handle" && name != "HandleFunc") {
				return true
			}
			if p, err := strconv.Unquote(lit.Value); err == nil && strings.HasPrefix(p, "/") {
				add(p)
			}
			return true
		})
	}
	n := len(patterns)
	if n < 50 || !slices.Contains(patterns, "/") || !slices.Contains(patterns, "/api/sessions/") ||
		!slices.Contains(patterns, "/agent/chat/stream") {
		t.Fatalf("found %d core patterns; the scan no longer matches how Run registers routes", n)
	}
	for _, p := range web.PWAFiles {
		add(p)
	}
	return patterns
}

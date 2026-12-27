package modhost

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/RapidataAI/poseidon-core/gateway/internal/agentapi"
	"github.com/RapidataAI/poseidon-core/gateway/internal/auth"
	"github.com/RapidataAI/poseidon-core/gateway/internal/chatstore"
	"github.com/RapidataAI/poseidon-core/pkg/ctxutil"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
)

type route struct {
	surface moduleapi.Surface
	pattern string
	handler http.Handler
	note    moduleapi.Note
}

// moduleHost is the moduleapi.Host one module sees during Provision.
type moduleHost struct {
	h *Host
	m *module
}

// useSeam reports a use the module's manifest does not declare: to cfg.Misuse in tests, else logged once per seam.
func (mh *moduleHost) useSeam(s moduleapi.Seam) {
	if err := mh.m.man.CheckSeam(s); err != nil {
		if mh.h.cfg.Misuse != nil {
			mh.h.cfg.Misuse(string(s), err)
			return
		}
		if _, dup := mh.m.undeclaredSeams.LoadOrStore(s, true); !dup {
			mh.h.cfg.Log.Error("modules: undeclared seam", "module", mh.m.man.ID, "seam", s, "error", err)
		}
	}
}

func (mh *moduleHost) Logger() *slog.Logger { return mh.h.cfg.Log.With("module", mh.m.man.ID) }

// DB is nil only on a harness host built without a database.
func (mh *moduleHost) DB() *pgxpool.Pool {
	if mh.h.cfg.DB == nil {
		return nil
	}
	return mh.h.cfg.DB.Pool
}

func (mh *moduleHost) Settings() moduleapi.Settings { return mh.m.snapshot() }
func (mh *moduleHost) Getenv(key string) string     { return mh.m.snapshot().Getenv(key) }
func (mh *moduleHost) Metrics() moduleapi.Metrics   { return mh.h.cfg.Metrics }

func (mh *moduleHost) Enabled(id string) bool {
	m := mh.h.byID[id]
	return m != nil && m.enabled
}

func (mh *moduleHost) Spawner() moduleapi.Spawner {
	if sp := mh.h.svc.Spawner; sp != nil {
		return ctxStrippedSpawner{inner: sp}
	}
	return noSpawner{}
}

type ctxStrippedSpawner struct{ inner moduleapi.Spawner }

func (s ctxStrippedSpawner) Prepare(ctx context.Context, req moduleapi.SpawnRequest) (moduleapi.SpawnPlan, error) {
	p, err := s.inner.Prepare(ctxutil.WithoutValues(ctx), req)
	if err != nil || p == nil {
		return nil, err
	}
	return ctxStrippedSpawnPlan{inner: p}, nil
}

func (s ctxStrippedSpawner) Spawn(ctx context.Context, req moduleapi.SpawnRequest,
	fn func(context.Context, pgx.Tx, moduleapi.Spawned) error,
) (moduleapi.Spawned, error) {
	wrapped := fn
	if fn != nil && ctx != nil {
		wrapped = func(txCtx context.Context, tx pgx.Tx, sp moduleapi.Spawned) error {
			return fn(mergedValueContext{Context: txCtx, values: ctx}, tx, sp)
		}
	}
	return s.inner.Spawn(ctxutil.WithoutValues(ctx), req, wrapped)
}

type mergedValueContext struct {
	context.Context
	values context.Context
}

func (c mergedValueContext) Value(key any) any {
	if v := c.Context.Value(key); v != nil {
		return v
	}
	return c.values.Value(key)
}

type ctxStrippedSpawnPlan struct{ inner moduleapi.SpawnPlan }

func (p ctxStrippedSpawnPlan) VesselName() string { return p.inner.VesselName() }
func (p ctxStrippedSpawnPlan) Enqueue(ctx context.Context, tx pgx.Tx) (moduleapi.Spawned, error) {
	return p.inner.Enqueue(ctxutil.WithoutValues(ctx), tx)
}

// errNoSpawner is every spawn on a host main gave no Spawner (tests only).
var errNoSpawner = errors.New("modhost: no spawner configured")

type noSpawner struct{}

func (noSpawner) Prepare(context.Context, moduleapi.SpawnRequest) (moduleapi.SpawnPlan, error) {
	return nil, errNoSpawner
}

func (noSpawner) Spawn(context.Context, moduleapi.SpawnRequest,
	func(context.Context, pgx.Tx, moduleapi.Spawned) error,
) (moduleapi.Spawned, error) {
	return moduleapi.Spawned{}, errNoSpawner
}

// readOnlyAuthz narrows moduleHost.Authz() to moduleapi.Authz so modules cannot type-assert Register/Withdraw.
type readOnlyAuthz struct{ inner moduleapi.Authz }

func (a readOnlyAuthz) Can(ctx context.Context, userID string, c moduleapi.Capability) bool {
	return a.inner.Can(ctxutil.WithoutValues(ctx), userID, c)
}
func (a readOnlyAuthz) CanOn(ctx context.Context, userID string, p moduleapi.Permission, resource string) bool {
	return a.inner.CanOn(ctxutil.WithoutValues(ctx), userID, p, resource)
}
func (a readOnlyAuthz) Resources(ctx context.Context, userID string, p moduleapi.Permission) ([]string, bool) {
	return a.inner.Resources(ctxutil.WithoutValues(ctx), userID, p)
}
func (a readOnlyAuthz) Paused(ctx context.Context, userID string) error {
	return a.inner.Paused(ctxutil.WithoutValues(ctx), userID)
}

func (mh *moduleHost) Authz() moduleapi.Authz {
	if a := mh.h.svc.Authz; a != nil {
		return readOnlyAuthz{inner: a}
	}
	return unwiredAuthz{}
}

// errUnwired is every user lookup on a host main gave no Users (tests only).
var errUnwired = errors.New("modhost: no authz or users configured")

// unwiredAuthz fails closed: it grants nothing.
type unwiredAuthz struct{}

func (unwiredAuthz) Can(context.Context, string, moduleapi.Capability) bool { return false }
func (unwiredAuthz) CanOn(context.Context, string, moduleapi.Permission, string) bool {
	return false
}
func (unwiredAuthz) Resources(context.Context, string, moduleapi.Permission) ([]string, bool) {
	return nil, false
}
func (unwiredAuthz) Paused(context.Context, string) error { return nil }

func (mh *moduleHost) Users() moduleapi.Users {
	if u := mh.h.svc.Users; u != nil {
		return ctxStrippedUsers{inner: u}
	}
	return unwiredUsers{}
}

type ctxStrippedUsers struct{ inner moduleapi.Users }

func (u ctxStrippedUsers) Lookup(ctx context.Context, email string) (moduleapi.User, bool, error) {
	return u.inner.Lookup(ctxutil.WithoutValues(ctx), email)
}
func (u ctxStrippedUsers) Ensure(ctx context.Context, email, name string) (moduleapi.User, error) {
	return u.inner.Ensure(ctxutil.WithoutValues(ctx), email, name)
}
func (u ctxStrippedUsers) ByID(ctx context.Context, ids []string) (map[string]moduleapi.User, error) {
	return u.inner.ByID(ctxutil.WithoutValues(ctx), ids)
}
func (u ctxStrippedUsers) ByEmail(ctx context.Context, emails []string) (map[string]moduleapi.User, error) {
	return u.inner.ByEmail(ctxutil.WithoutValues(ctx), emails)
}
func (u ctxStrippedUsers) All(ctx context.Context) ([]moduleapi.User, error) {
	return u.inner.All(ctxutil.WithoutValues(ctx))
}
func (u ctxStrippedUsers) ByIdentity(ctx context.Context, kind, issuer, externalID string) (moduleapi.User, bool, error) {
	return u.inner.ByIdentity(ctxutil.WithoutValues(ctx), kind, issuer, externalID)
}
func (u ctxStrippedUsers) Link(ctx context.Context, userID string, acct moduleapi.Account) error {
	return u.inner.Link(ctxutil.WithoutValues(ctx), userID, acct)
}
func (u ctxStrippedUsers) RedeemLinkCode(ctx context.Context, code string, acct moduleapi.Account) (moduleapi.User, error) {
	return u.inner.RedeemLinkCode(ctxutil.WithoutValues(ctx), code, acct)
}

type unwiredUsers struct{}

func (unwiredUsers) Lookup(context.Context, string) (moduleapi.User, bool, error) {
	return moduleapi.User{}, false, errUnwired
}
func (unwiredUsers) Ensure(context.Context, string, string) (moduleapi.User, error) {
	return moduleapi.User{}, errUnwired
}
func (unwiredUsers) ByID(context.Context, []string) (map[string]moduleapi.User, error) {
	return nil, errUnwired
}
func (unwiredUsers) ByEmail(context.Context, []string) (map[string]moduleapi.User, error) {
	return nil, errUnwired
}
func (unwiredUsers) All(context.Context) ([]moduleapi.User, error) { return nil, errUnwired }
func (unwiredUsers) ByIdentity(context.Context, string, string, string) (moduleapi.User, bool, error) {
	return moduleapi.User{}, false, errUnwired
}
func (unwiredUsers) Link(context.Context, string, moduleapi.Account) error { return errUnwired }
func (unwiredUsers) RedeemLinkCode(context.Context, string, moduleapi.Account) (moduleapi.User, error) {
	return moduleapi.User{}, errUnwired
}

func (mh *moduleHost) Dashboard() moduleapi.Router {
	return surfaceRouter{mh, moduleapi.SurfaceDashboard}
}
func (mh *moduleHost) Webhook() moduleapi.Router { return surfaceRouter{mh, moduleapi.SurfaceWebhook} }
func (mh *moduleHost) Page() moduleapi.Router    { return surfaceRouter{mh, moduleapi.SurfacePage} }
func (mh *moduleHost) Agent() moduleapi.AgentRouter {
	return agentRouter{mh}
}

func (mh *moduleHost) Worker(name string, run func(ctx context.Context)) {
	if mh.m.sealed || run == nil {
		panic("modhost: module " + mh.m.man.ID + " registered worker " + name + " outside Provision or without a function")
	}
	mh.m.workers = append(mh.m.workers, worker{name: name, run: run})
}

func (mh *moduleHost) add(s moduleapi.Surface, pattern string, h http.Handler, note moduleapi.Note) {
	m := mh.m
	if m.sealed {
		panic("modhost: module " + m.man.ID + " registered " + pattern + " outside Provision")
	}
	if isNilHandler(h) {
		panic("modhost: module " + m.man.ID + " registered " + pattern + " without a handler")
	}
	if err := m.man.CheckRoute(s, pattern); err != nil {
		panic("modhost: " + err.Error())
	}
	if s == moduleapi.SurfaceAgent {
		if err := note.Validate(); err != nil {
			panic("modhost: module " + m.man.ID + " " + pattern + ": " + err.Error())
		}
		h = m.man.GateShared(pattern, h)
	}
	// Not mh.Authz(): its context stripping would drop the request's role memo the access gate set.
	h = m.man.RequirePermission(s, pattern, mh.h.svc.Authz, h)
	m.routes = append(m.routes, route{surface: s, pattern: pattern, handler: h, note: note})
}

type surfaceRouter struct {
	mh *moduleHost
	s  moduleapi.Surface
}

func (r surfaceRouter) Handle(pattern string, h http.Handler) {
	r.mh.add(r.s, pattern, h, moduleapi.Note{})
}

func (r surfaceRouter) HandleFunc(pattern string, h func(http.ResponseWriter, *http.Request)) {
	if h == nil {
		panic("modhost: module " + r.mh.m.man.ID + " registered " + pattern + " without a handler")
	}
	r.Handle(pattern, http.HandlerFunc(h))
}

type agentRouter struct{ mh *moduleHost }

func (r agentRouter) Handle(pattern string, h http.Handler, note moduleapi.Note) {
	r.mh.add(moduleapi.SurfaceAgent, pattern, h, r.mh.checkNote(note))
}

func (r agentRouter) PostNote(req *http.Request, sessionKey, note string, action moduleapi.ChatAction) {
	if r.mh.claims(action.Kind) {
		r.mh.h.notes.Post(req, sessionKey, note, msgAction(action))
	}
}

func msgAction(a moduleapi.ChatAction) chatstore.MsgAction {
	return chatstore.MsgAction{Kind: a.Kind, URL: a.URL, Label: a.Label, Ref: a.Ref}
}

func describer(log *slog.Logger, module string, d moduleapi.Describer) agentapi.Describer {
	return func(c agentapi.ActionCall) (note string, action chatstore.MsgAction, ok bool) {
		defer func() {
			if r := recover(); r != nil {
				if log != nil {
					log.Error("modules: agent route describer panicked; skipping chat note",
						"module", module, "path", c.Path, "panic", r)
				}
				note, action, ok = "", chatstore.MsgAction{}, false
			}
		}()
		n, a, valid := d(moduleapi.AgentCall{Method: c.Method, Path: c.Path, Query: c.Query, Body: c.Body, Resp: c.Resp})
		return n, msgAction(a), valid
	}
}

// Surfaces are the core's auth middlewares, one per surface; the webhook surface has
// none (a module verifies its own signature).
type Surfaces struct {
	Dashboard func(http.Handler) http.Handler
	Agent     func(http.Handler) http.Handler
	// Page signs a browser navigation in or redirects it to sign in; nil uses Dashboard.
	Page func(http.Handler) http.Handler
	// Notes posts Noted agent routes' notes into the calling chat.
	Notes *agentapi.ActionNotes
	// Core is every pattern core registered on the mux. A module prefix that reaches one
	// fails that module and stays unmounted, so core keeps the path and the gateway boots.
	Core []string
	// Reserved lists core or SPA paths that modules may never claim even when optional core
	// features (such as OIDC) are switched off.
	Reserved []string
	// Open are core subtree patterns ("/api/sessions/") a module prefix may sit inside;
	// it still may not be or cover one.
	Open []string
}

type entry struct {
	pattern string
	handler http.Handler
}

// Mount registers every module's routes on mux behind its surface's auth, stubs for
// disabled and failed modules' paths, and GET /api/modules. Call it once, after
// Provision and after core registered its own routes.
func (h *Host) Mount(mux *http.ServeMux, s Surfaces) {
	h.notes = s.Notes
	core := append(slices.Clone(s.Core), modulesRoute)
	core = append(core, s.Reserved...)
	taken := append(slices.Clone(s.Core), modulesRoute)
	for _, m := range h.order {
		var plan []entry
		if m.status() == StatusOK && (h.requiresFailed(m) || h.usedServiceFailed(m)) {
			h.fail(m, "mount", errors.New("a module it depends on failed"))
		}
		if m.status() == StatusOK {
			var err error
			if plan, err = h.routePlan(m, s, core, taken); err != nil {
				h.fail(m, "mount", err)
			}
		}
		if m.status() != StatusOK {
			plan = h.stubPlan(m, core, taken, s.Open)
			h.stubHosts(m)
		}
		for _, e := range plan {
			handler := e.handler
			if m.status() == StatusOK {
				mod, live := m, e.handler
				stub := stubHandler(mod)
				handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if mod.status() != StatusOK {
						stub.ServeHTTP(w, r)
						return
					}
					live.ServeHTTP(w, r)
				})
			}
			mux.Handle(e.pattern, handler)
			taken = append(taken, e.pattern)
		}
	}
	mux.Handle(modulesRoute, s.Dashboard(http.HandlerFunc(h.handleList)))
	h.Seal()
}

const modulesRoute = "/api/modules"

// routePlan is what a provisioned module puts on the gateway mux: per surface, one inner
// mux serving its routes behind that surface's auth, reached through each prefix and its
// subtree, so an unmatched path there gets the module's 404 or 405 rather than the SPA.
func (h *Host) routePlan(m *module, s Surfaces, core, taken []string) (plan []entry, err error) {
	defer func() {
		if r := recover(); r != nil {
			plan, err = nil, fmt.Errorf("register routes: %v", r)
		}
	}()
	if err := reachesCore(m.man, core, s.Open); err != nil {
		return nil, err
	}
	if err := checkAccessRoutes(m); err != nil {
		return nil, err
	}
	for _, surface := range moduleapi.Surfaces() {
		plan = append(plan, h.surfacePlan(m, surface, s)...)
	}
	if err := fits(plan, taken); err != nil {
		return nil, err
	}
	return plan, nil
}

// surfacePlan puts each prefix, its subtree and every method-less route on the gateway
// mux, never a method pattern: route telemetry is labeled by the gateway mux's pattern.
func (h *Host) surfacePlan(m *module, surface moduleapi.Surface, s Surfaces) []entry {
	prefixes := m.man.Paths.Of(surface)
	if len(prefixes) == 0 {
		return nil
	}
	inner := http.NewServeMux()
	var outer []string
	var dashRoutes []route
	var served http.Handler
	paged := false
	for _, rt := range m.routes {
		_, path := moduleapi.SplitPattern(rt.pattern)
		under := slices.ContainsFunc(prefixes, func(p string) bool { return moduleapi.Covers(p, path) })
		if surface == moduleapi.SurfaceDashboard && rt.surface == moduleapi.SurfacePage && under {
			paged = true
			continue
		}
		if rt.surface != surface || !under {
			continue
		}
		dashRoutes = append(dashRoutes, rt)
	}
	if paged {
		served, outer = h.buildPagedDashboardHandler(m, prefixes, dashRoutes, s)
	} else {
		served, outer = h.buildSurfaceHandler(m, surface, prefixes, dashRoutes, s, inner)
	}
	var plan []entry
	for _, p := range distinct(outer) {
		plan = append(plan, entry{p, served})
	}
	return plan
}

func (h *Host) buildPagedDashboardHandler(
	m *module, prefixes []string, dashRoutes []route, s Surfaces,
) (http.Handler, []string) {
	pageMux := http.NewServeMux()
	dashMux := http.NewServeMux()
	var outer []string
	for _, rt := range m.routes {
		_, path := moduleapi.SplitPattern(rt.pattern)
		under := slices.ContainsFunc(prefixes, func(p string) bool { return moduleapi.Covers(p, path) })
		if rt.surface == moduleapi.SurfacePage && under {
			pageMux.Handle(rt.pattern, withViewer(moduleapi.SurfacePage, rt.handler))
		}
	}
	for _, rt := range dashRoutes {
		handler := rt.handler
		if d := rt.note.Describer(); d != nil {
			handler = s.Notes.WrapDescriber(describer(h.cfg.Log, m.man.ID, d), handler)
		}
		dashMux.Handle(rt.pattern, withViewer(moduleapi.SurfaceDashboard, handler))
		if method, _ := moduleapi.SplitPattern(rt.pattern); method == "" {
			outer = append(outer, rt.pattern)
		}
	}
	for _, p := range prefixes {
		outer = append(outer, p, p+"/")
	}
	pageServed := s.page()(pageMux)
	dashServed := s.Dashboard(dashMux)
	served := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, pagePat := pageMux.Handler(r)
		_, dashPat := dashMux.Handler(r)
		_, pagePath := moduleapi.SplitPattern(pagePat)
		pageRedirect := pagePat != "" && strings.HasSuffix(pagePath, "/") &&
			!strings.HasSuffix(r.URL.Path, "/") &&
			strings.Count(pagePath, "/") == strings.Count(r.URL.Path, "/")+1
		if pagePat != "" && (!pageRedirect || dashPat == "") {
			pageServed.ServeHTTP(w, r)
			return
		}
		dashServed.ServeHTTP(w, r)
	})
	return served, outer
}

func (h *Host) buildSurfaceHandler(
	m *module, surface moduleapi.Surface, prefixes []string, dashRoutes []route, s Surfaces, inner *http.ServeMux,
) (http.Handler, []string) {
	var outer []string
	for _, rt := range dashRoutes {
		handler := rt.handler
		if d := rt.note.Describer(); d != nil {
			handler = s.Notes.WrapDescriber(describer(h.cfg.Log, m.man.ID, d), handler)
		}
		inner.Handle(rt.pattern, handler)
		if method, _ := moduleapi.SplitPattern(rt.pattern); method == "" {
			outer = append(outer, rt.pattern)
		}
	}
	for _, p := range prefixes {
		outer = append(outer, p, p+"/")
	}
	served := withViewer(surface, inner)
	switch surface {
	case moduleapi.SurfaceDashboard:
		served = s.Dashboard(served)
	case moduleapi.SurfaceAgent:
		served = s.Agent(served)
	case moduleapi.SurfacePage:
		served = s.page()(served)
	case moduleapi.SurfaceSidecar:
		// Each route already carries its module's SidecarAuth; core auth never goes in front.
	case moduleapi.SurfacePublic:
		// Anyone may call it: the module gates each request itself.
	}
	return served, outer
}

// checkAccessRoutes refuses an Access.Routes entry naming a pattern the module does not register on a surface
// that checks permissions: a sidecar or public route would mount with the entry never enforced.
func checkAccessRoutes(m *module) error {
	for pattern := range m.man.Access.Routes {
		if !slices.ContainsFunc(m.routes, func(rt route) bool { return rt.pattern == pattern && rt.surface.Permissioned() }) {
			return fmt.Errorf("Access.Routes names %q, which is no dashboard, page or agent route of the module", pattern)
		}
	}
	return nil
}

func (s Surfaces) page() func(http.Handler) http.Handler {
	if s.Page != nil {
		return s.Page
	}
	return s.Dashboard
}

// stubHandler answers dynamically for a disabled (404) or failed (503) module, including
// modules that fail during Seal after Mount installed their routes.
func stubHandler(m *module) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		status, code := http.StatusNotFound, "module_disabled"
		if m.status() == StatusFailed {
			status, code = http.StatusServiceUnavailable, "module_unavailable"
		}
		moduleapi.WriteJSONStatus(w, status, map[string]string{"error": code, "module": m.man.ID})
	})
}

func (h *Host) stubPlan(m *module, core, taken, open []string) []entry {
	stub := stubHandler(m)
	var plan []entry
	for _, surface := range moduleapi.Surfaces() {
		for _, p := range m.man.Paths.Of(surface) {
			pair := []entry{{p, stub}, {p + "/", stub}}
			err := reachesCore(moduleapi.Manifest{Paths: pathsOn(surface, p)}, core, open)
			if err == nil {
				err = fits(append(slices.Clone(plan), pair...), taken)
			}
			if err != nil {
				h.cfg.Log.Error("modules: leaving a module path to core", "module", m.man.ID, "error", err)
				continue
			}
			plan = append(plan, pair...)
		}
	}
	return plan
}

func pathsOn(surface moduleapi.Surface, prefix string) moduleapi.Paths {
	var p moduleapi.Paths
	switch surface {
	case moduleapi.SurfaceDashboard:
		p.Dashboard = []string{prefix}
	case moduleapi.SurfaceAgent:
		p.Agent = []string{prefix}
	case moduleapi.SurfaceWebhook:
		p.Webhook = []string{prefix}
	case moduleapi.SurfaceSidecar:
		p.Sidecar = []string{prefix}
	case moduleapi.SurfacePage:
		p.Page = []string{prefix}
	case moduleapi.SurfacePublic:
		p.Public = []string{prefix}
	}
	return p
}

// reachesCore names a prefix that is, covers or sits inside a core route. Sitting inside
// "/", a surface root ("/webhook/" is core's 404 fallback) or an open subtree is allowed.
func reachesCore(man moduleapi.Manifest, core, open []string) error {
	for _, surface := range moduleapi.Surfaces() {
		for _, p := range man.Paths.Of(surface) {
			for _, c := range core {
				if reaches(p, c, slices.Contains(open, c)) {
					return fmt.Errorf("%s path %s reaches the core route %q", surface, p, c)
				}
			}
		}
	}
	return nil
}

func reaches(prefix, corePattern string, open bool) bool {
	_, path := moduleapi.SplitPattern(corePattern)
	if i := strings.Index(path, "/"); i > 0 {
		path = path[i:]
	}
	if path == "" || path == "/" || slices.ContainsFunc(moduleapi.Surfaces(), func(s moduleapi.Surface) bool { return s.Root() == path }) {
		return false
	}
	if strings.HasSuffix(path, "/") && strings.HasPrefix(prefix, path) {
		return !open
	}
	return patternsIntersect(prefix, path)
}

// patternsIntersect reports whether any path matched by prefix (or prefix/...) can also match corePath.
func patternsIntersect(prefix, corePath string) bool {
	pSegs := splitSegments(strings.TrimSuffix(prefix, "/"))
	trailingSlash := strings.HasSuffix(corePath, "/")
	cSegs := splitSegments(strings.TrimSuffix(corePath, "/"))
	multi := trailingSlash
	if n := len(cSegs); n > 0 && strings.HasPrefix(cSegs[n-1], "{") && strings.HasSuffix(cSegs[n-1], "...}") {
		multi = true
	}
	for i := 0; i < len(pSegs) && i < len(cSegs); i++ {
		cs := cSegs[i]
		switch {
		case strings.HasPrefix(cs, "{") && strings.HasSuffix(cs, "...}"):
			return true
		case cs == "{$}" || cs == "":
			return false
		case strings.HasPrefix(cs, "{") && strings.HasSuffix(cs, "}"):
			continue
		case cs != pSegs[i]:
			return false
		}
	}
	if len(pSegs) <= len(cSegs) {
		return true
	}
	return multi
}

func splitSegments(p string) []string {
	trimmed := strings.TrimPrefix(p, "/")
	if trimmed == "" {
		return nil
	}
	return strings.Split(trimmed, "/")
}

// distinct drops each pattern that matches the same requests as one before it ("/x/"
// after "/x/{rest...}"), which ServeMux would refuse.
func distinct(patterns []string) []string {
	scratch := http.NewServeMux()
	var out []string
	for _, p := range patterns {
		if register(scratch, p) == nil {
			out = append(out, p)
		}
	}
	return out
}

// fits reports the first pattern in plan that ServeMux would refuse next to taken: on
// the gateway mux that refusal is a panic at boot.
func fits(plan []entry, taken []string) error {
	scratch := http.NewServeMux()
	for _, p := range taken {
		_ = register(scratch, p)
	}
	for _, e := range plan {
		if err := register(scratch, e.pattern); err != nil {
			return err
		}
	}
	return nil
}

func register(mux *http.ServeMux, pattern string) (err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("%v", r)
		}
	}()
	mux.Handle(pattern, http.NotFoundHandler())
	return nil
}

// withViewer puts the caller the surface's auth established into the request context.
func withViewer(surface moduleapi.Surface, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if v, ok := viewerOf(surface, r); ok {
			r = r.WithContext(moduleapi.WithViewer(r.Context(), v))
		}
		next.ServeHTTP(w, r)
	})
}

func viewerOf(surface moduleapi.Surface, r *http.Request) (moduleapi.Viewer, bool) {
	ctx := r.Context()
	switch surface {
	case moduleapi.SurfaceDashboard, moduleapi.SurfacePage:
		if u := auth.UserFromContext(ctx); u != nil {
			return moduleapi.Viewer{UserID: u.ID, Email: u.Email, Name: u.Name, Surface: surface}, true
		}
	case moduleapi.SurfaceAgent:
		if v := agentapi.VesselFromContext(ctx); v != nil {
			return moduleapi.Viewer{Surface: surface, Vessel: v.Name,
				VesselOwnerID: v.Spec.OwnerID, VesselOwnerEmail: v.Spec.OwnerEmail, VesselOwnerName: v.Spec.OwnerName,
				Profile: v.Spec.Profile, Web: v.Spec.Profile != "" && agentapi.ProfileFromContext(ctx).Web,
				SharedPolicy: agentapi.SharedPolicyFromContext(ctx)}, true
		}
	}
	return moduleapi.Viewer{}, false
}

type moduleInfo struct {
	ID      string   `json:"id"`
	Title   string   `json:"title"`
	Owners  []string `json:"owners"`
	Enabled bool     `json:"enabled"`
	Status  Status   `json:"status"`
}

// handleList serves GET /api/modules: every compiled-in module and its state.
func (h *Host) handleList(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		moduleapi.WriteError(w, http.StatusMethodNotAllowed, "method_not_allowed", "GET only")
		return
	}
	out := make([]moduleInfo, 0, len(h.order))
	for _, m := range h.byRegistry() {
		out = append(out, moduleInfo{ID: m.man.ID, Title: m.man.Title, Owners: m.man.Owners, Enabled: m.enabled, Status: m.status()})
	}
	moduleapi.WriteJSON(w, out)
}

// AllowCrossOriginPosts runs after Mount so failed modules cannot exempt a core route.
func (h *Host) AllowCrossOriginPosts(csrf *http.CrossOriginProtection) {
	for _, m := range h.byRegistry() {
		if m.status() != StatusOK {
			continue
		}
		for _, rt := range m.routes {
			path, post := strings.CutPrefix(rt.pattern, "POST ")
			if post && rt.surface == moduleapi.SurfaceDashboard && strings.HasPrefix(path, "/api/") &&
				!strings.ContainsAny(path, "{}%") && !strings.HasSuffix(path, "/") && slices.Contains(m.man.CrossOriginPOST, path) {
				csrf.AddInsecureBypassPattern(rt.pattern)
			}
		}
	}
}

// warnUnmatchedShared logs each Manifest.Shared entry m registered no route for: a Gated one then gates nothing.
// A route registered only when configured logs this wherever it is not.
func (h *Host) warnUnmatchedShared(m *module) {
	matches := func(e string) bool {
		return slices.ContainsFunc(m.routes, func(r route) bool {
			return r.surface == moduleapi.SurfaceAgent && moduleapi.SharedEntryMatches(e, r.pattern)
		})
	}
	under := func(prefix string) bool {
		return slices.ContainsFunc(m.routes, func(r route) bool {
			_, path := moduleapi.SplitPattern(r.pattern)
			return r.surface == moduleapi.SurfaceAgent && moduleapi.Covers(strings.TrimSuffix(prefix, "/"), path)
		})
	}
	for _, e := range m.man.Shared.Entries() {
		if !matches(e) {
			h.cfg.Log.Warn("modules: a shared-route verdict names no registered route", "module", m.man.ID, "entry", e)
		}
	}
	for prefix := range m.man.Shared.AllowedUnder {
		if !under(prefix) {
			h.cfg.Log.Warn("modules: a shared allowed prefix covers no registered route", "module", m.man.ID, "prefix", prefix)
		}
	}
}

// Package moduleapi is the contract a Poseidon feature module compiles against: its
// manifest, the Host the gateway hands it at boot, and the per-surface routers.
// It imports nothing from gateway/internal, so a module in another repository can
// implement it. docs/design/modules.md is the full contract.
package moduleapi

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/RapidataAI/poseidon-core/pkg/packs"
)

// Module is one feature compiled into the gateway.
// Frozen: new behaviour comes as optional interfaces detected by type assertion.
type Module interface {
	Manifest() Manifest
	// Provision builds stores and registers routes and workers. It must not start
	// goroutines: Host.Worker runs them once the gateway is about to serve.
	Provision(ctx context.Context, h Host) error
}

// Preflighter is a module that checks its configuration before the gateway serves /health, so a chart/binary
// mismatch stalls the rollout on healthy replicas instead of failing only the module. Called only while it is on;
// getenv is its Host.Getenv.
type Preflighter interface {
	Preflight(getenv func(string) string, log *slog.Logger) error
}

// Manifest is what the gateway knows about a module before provisioning it.
type Manifest struct {
	// CrossOriginPOST lists exact dashboard POST paths whose handlers enforce their own Origin and content type.
	CrossOriginPOST []string
	// ID is permanent: it names the Postgres schema, the route stubs, the UI module
	// and the Helm key.
	ID    string
	Title string
	// Owners are GitHub handles ("@name"); CODEOWNERS must list them on the module.
	Owners []string
	// Requires lists module ids that must be enabled for this one to be.
	Requires []string
	// Uses lists module ids this one reaches through Services() while they are on: they
	// provision first, and this one stays on without them (Use answers ok=false).
	Uses []string
	// Migrations holds golang-migrate files at its root, applied to schema Schema().
	// Nil when the module owns no tables.
	Migrations fs.FS
	Paths      Paths
	// HostEnv names env vars holding a URL whose host the module serves whole through Hosts().Host;
	// while the module is disabled or failed, that host answers like its prefixes.
	HostEnv []string
	// NamespaceEnv names env vars holding a namespace the module runs pods in, whose logs
	// Cluster().PodLogs then reads beside the sessions namespace's.
	NamespaceEnv []string
	// Agents are the providers, harnesses and model families it brings (Host.Agents).
	Agents AgentIDs
	// Harnesses describe the harnesses Agents lists, on or off; an id none describes runs with core's defaults.
	Harnesses []Harness
	// Profiles are the narrowed vessels it spawns (SpawnRequest.Profile).
	Profiles []Profile
	// Permissions are its own actions, decided by Authz.Can while it is on, beside the implicit "<id>.view".
	Permissions []PermissionRule
	// Access gives "<id>.view" its default role and names the routes another permission guards.
	Access Access
	// Capabilities are its own privileged actions, decided by Authz.Can while it is on; Permissions replaces it.
	Capabilities []CapabilityRule
	// VCSProvider declares before Migrate that this module claims VCS PR opening and workload tokens;
	// if it fails during Migrate, Requires, or Provision, PR opening fails closed with 503.
	VCSProvider bool
	// Vessel marks a module that ships a vessel image; nil when it has none.
	Vessel *VesselPart
	// LegacyCredentialKeys names person Secret keys outside the module's prefix that it may read/migrate/delete.
	LegacyCredentialKeys []string
	// CredentialKinds are the keys it lets people store in Settings → Credentials, while it is on or off.
	CredentialKinds []CredentialKind
	// Shared says which agent routes refuse a shared vessel or check its policy themselves.
	Shared SharedRoutes
	// Settings are the environment variables it reads, beside HostEnv, NamespaceEnv and core's own.
	Settings []Setting
	// Seams are the parts of HostSeams it uses.
	Seams []Seam
}

// Paths are the route prefixes a module serves, per surface. A prefix covers itself
// and everything below it ("/api/x" covers "/api/x" and "/api/x/...").
type Paths struct {
	Dashboard []string
	Agent     []string
	Webhook   []string
	// Sidecar prefixes sit at the root ("/runner"), outside every other surface's root.
	Sidecar []string
	// Page prefixes sit under /auth/ and serve browser navigations (an OAuth callback) through Host.Page.
	Page []string
	// Public prefixes sit at the root ("/dump") with no core auth in front (SurfacePublic).
	Public []string
	// SessionActions are verbs served as POST /api/sessions/{id}/<verb> through
	// Sessions().Action; a disabled or failed module's verbs answer like its prefixes.
	SessionActions []string
	// ChatActions are verbs served as POST and DELETE /api/chats/{id}/<verb> through
	// Chats().Action, to anyone who may read the chat; a disabled module's answer like its prefixes.
	ChatActions []string
}

// Surface is who calls a route and how the gateway authenticates them.
type Surface string

// The surfaces a module can serve; SurfaceSidecar is in sidecar.go.
const (
	SurfaceDashboard Surface = "dashboard"
	SurfaceAgent     Surface = "agent"
	SurfaceWebhook   Surface = "webhook"
	// SurfacePage is browser navigation behind the session cookie (redirect to sign-in, never JSON 401).
	SurfacePage Surface = "page"
	// SurfacePublic serves root routes with no core auth in front; the module gates them itself.
	SurfacePublic Surface = "public"
)

var surfaces = []Surface{SurfaceDashboard, SurfaceAgent, SurfaceWebhook, SurfaceSidecar, SurfacePage, SurfacePublic}

// Surfaces lists every surface in a fixed order.
func Surfaces() []Surface { return slices.Clone(surfaces) }

// Root is the path every prefix on s sits under ("/api/" for the dashboard).
func (s Surface) Root() string { return surfaceRoots[s] }

// surfaceRoots is where each surface's prefixes must live; a webhook outside
// /webhook/ would skip the gateway's unauthenticated-404 fallback.
var surfaceRoots = map[Surface]string{
	SurfaceDashboard: "/api/",
	SurfaceAgent:     "/agent/",
	SurfaceWebhook:   "/webhook/",
	SurfaceSidecar:   "/",
	SurfacePage:      "/auth/",
	SurfacePublic:    "/",
}

// Of returns the prefixes declared for s.
func (p Paths) Of(s Surface) []string {
	switch s {
	case SurfaceDashboard:
		return p.Dashboard
	case SurfaceAgent:
		return p.Agent
	case SurfaceWebhook:
		return p.Webhook
	case SurfaceSidecar:
		return p.Sidecar
	case SurfacePage:
		return p.Page
	case SurfacePublic:
		return p.Public
	}
	return nil
}

// Host is what the gateway hands a module during Provision: the everyday part most modules live on, and the seams a
// module names in Manifest.Seams before it uses them.
type Host interface {
	HostEveryday
	HostSeams
}

// HostEveryday is the part of Host any module may use.
type HostEveryday interface {
	// Logger is tagged module=<id>.
	Logger() *slog.Logger
	// DB is the gateway's pool, never nil on a running gateway (a test host may lack one).
	// Queries name their tables schema-qualified; Provision must not query.
	DB() *pgxpool.Pool
	// Settings reads what Manifest.Settings declares, parsed.
	Settings() Settings
	// Getenv is a declared setting's raw value, else its Default, for a helper that takes a getenv.
	Getenv(key string) string
	// Metrics is what a module measures through; never nil.
	Metrics() Metrics
	Dashboard() Router
	Agent() AgentRouter
	Webhook() Router
	// Worker registers a background loop that runs on the one replica holding the workers
	// Lease until ctx ends. A panic or early return is logged and restarts it, backing off.
	Worker(name string, run func(ctx context.Context))
	// Enabled reports whether module id is switched on, only to hide or refuse this module's
	// own feature that leads into id; never to call into another module.
	Enabled(id string) bool
	// Spawner starts vessels; a module never writes a spawn request or names a vessel itself.
	Spawner() Spawner
	// Authz is core's role policy; a module checks it before acting for a person.
	Authz() Authz
	// Users are core's people, whom a module's person columns reference.
	Users() Users
	// Sessions is core's session list and its hooks.
	Sessions() SessionPoint
	// Inbox is where a module adds a bucket to every person's Inbox (InboxPoint).
	Inbox() InboxPoint
	// Navigation is where a module adds its top-bar badge (NavigationPoint).
	Navigation() NavigationPoint
	// Chats claims the module's chat note kinds, and posts notes and injects prompts
	// into chats outside an agent request (ChatPoint).
	Chats() ChatPoint
	// VCS is the version-control event bus: pull requests, pushes, reviews, comments, CI.
	VCS() VCS
	// Cluster is the Kubernetes cluster vessels run in, with its namespaces and vessels;
	// its client refuses Secrets (per-person secrets go through Vault).
	Cluster() Cluster
	// Sidecar registers routes for the module's own pod process behind auth alone (SurfaceSidecar).
	Sidecar(auth SidecarAuth) Router
	// Vessels shapes every vessel core creates (the write-run runner sidecar).
	Vessels() VesselPoint
	// Vault holds per-person secrets in the gateway's namespace, scoped to this module.
	Vault() SecretVault
	// PersonCredentials keeps the module's keys in each person's credential Secret, under "<module id>-".
	PersonCredentials() PersonCredentials
	// ChatAuthors says who opened a vessel's chat and who prompted it last.
	ChatAuthors() ChatAuthors
	// Hosts serves the module's own host (a subdomain) before the gateway's routes.
	Hosts() HostRoutes
	// Identity says who sent a request the module serves outside the surfaces' auth.
	Identity() Identity
	// Page registers browser navigations behind the session cookie, a request without one being
	// sent to sign in (SurfacePage); patterns sit under Paths.Page or Paths.Dashboard.
	Page() Router
	// Public registers root routes with no core auth in front; the module gates them (SurfacePublic).
	Public() Router
	// Agents serves the providers, harnesses and model families Manifest.Agents declares.
	Agents() AgentPoint
	// Services hands a module's own typed API to the modules that Require it (ServicePoint).
	Services() ServicePoint
	// Fanout carries the module's live events to subscribers on the other gateway replicas.
	Fanout() Fanout
}

// Fanout relays small live events between gateway replicas, best-effort: a payload over
// MaxFanoutPayload, or one sent while Postgres is unreachable, reaches this replica alone.
type Fanout interface {
	// Publish sends payload under key to every other replica's Subscribe on topic.
	Publish(topic, key string, payload []byte)
	// Subscribe calls fn for each payload another replica published on topic; Provision only.
	Subscribe(topic string, fn func(key string, payload []byte))
}

// MaxFanoutPayload is the largest payload Fanout relays: base64 of it must fit Postgres
// NOTIFY's 8000 bytes beside the envelope.
const MaxFanoutPayload = 5000

// Router registers routes on one surface. Patterns are full ServeMux patterns
// ("GET /api/x/{id}") under the surface's declared Paths; one outside them panics,
// which the gateway turns into the module failing to provision.
type Router interface {
	Handle(pattern string, h http.Handler)
	HandleFunc(pattern string, h func(http.ResponseWriter, *http.Request))
}

// AgentRouter registers /agent routes, each with its chat-note decision.
type AgentRouter interface {
	Handle(pattern string, h http.Handler, note Note)
	// PostNote records a note for an InHandler route into the chat sessionKey names (the
	// call's body or query sessionKey), or with "" the one its X-Poseidon-Session names.
	PostNote(r *http.Request, sessionKey, note string, action ChatAction)
}

// AgentCall is one successful agent write, as a Describer sees it. Body and Resp are
// capped at 64 KiB.
type AgentCall struct {
	Method string
	Path   string
	Query  url.Values
	Body   []byte
	Resp   []byte
}

// ChatAction is the link on a chat note. Kind is persisted in chat history: never
// rename one. The dashboard picks the note's icon by the part before the first dot.
type ChatAction struct {
	Kind  string
	URL   string
	Label string
	Ref   string
}

// Describer turns a successful agent write into a chat note; ok=false posts nothing.
type Describer func(c AgentCall) (note string, action ChatAction, ok bool)

// Note is an agent route's decision about the calling chat: Noted, Quiet or InHandler.
// The zero Note is refused at registration.
type Note struct {
	describe  Describer
	quiet     string
	inHandler bool
}

// Noted posts describe's note after every successful non-GET call. A repeat of the
// same kind and target from the same chat stays silent for ten minutes.
func Noted(describe Describer) Note { return Note{describe: describe} }

// Quiet posts nothing; reason says why a person need not see the call.
func Quiet(reason string) Note { return Note{quiet: reason} }

// InHandler means the handler posts its own note through AgentRouter.PostNote.
func InHandler() Note { return Note{inHandler: true} }

// Describer returns the route's describer, nil unless Noted.
func (n Note) Describer() Describer { return n.describe }

// QuietReason returns the reason and true when the route is Quiet.
func (n Note) QuietReason() (string, bool) { return n.quiet, n.quiet != "" }

// IsInHandler reports whether the handler posts its own note.
func (n Note) IsInHandler() bool { return n.inHandler }

// Validate refuses the zero Note and a Quiet without a reason.
func (n Note) Validate() error {
	if n.describe == nil && !n.inHandler && strings.TrimSpace(n.quiet) == "" {
		return errors.New("an agent route needs moduleapi.Noted, moduleapi.Quiet with a reason, or moduleapi.InHandler")
	}
	return nil
}

var idPattern = regexp.MustCompile(`^[a-z][a-z0-9]*(-[a-z0-9]+)*$`)

const (
	// maxModuleID fits a module's Postgres schema and Helm key; maxImageModuleID is the Vessel CRD's
	// spec.moduleImages[].id cap, which a module with a vessel image must fit.
	maxModuleID      = 63
	maxImageModuleID = 40
	maxAgentID       = 63
)

// reservedModuleIDs name Postgres schemas, the Helm chart's own keys under modules and core pack features.
var reservedModuleIDs = []string{"public", "core", "information-schema", "preset", "compiled", "requires", "settings", packs.FeatureExposures}

// Namespaces are the non-empty values of the module's NamespaceEnv.
func (m Manifest) Namespaces(getenv func(string) string) []string {
	var out []string
	for _, env := range m.NamespaceEnv {
		if ns := strings.TrimSpace(getenv(env)); ns != "" {
			out = append(out, ns)
		}
	}
	return out
}

// Schema is the Postgres schema the module's tables live in.
func (m Manifest) Schema() string { return strings.ReplaceAll(m.ID, "-", "_") }

// Validate checks the manifest's own consistency; the gateway refuses to boot on an error.
func (m Manifest) Validate() error {
	if !idPattern.MatchString(m.ID) || len(m.ID) > maxModuleID {
		return fmt.Errorf("module id %q: want lower-case words joined by '-', at most %d long", m.ID, maxModuleID)
	}
	if slices.Contains(reservedModuleIDs, m.ID) || strings.HasPrefix(m.ID, "pg-") {
		return fmt.Errorf("module id %q is reserved", m.ID)
	}
	if m.Vessel != nil && len(m.ID) > maxImageModuleID {
		return fmt.Errorf("module id %q: a module with a vessel image takes an id at most %d long", m.ID, maxImageModuleID)
	}
	if strings.TrimSpace(m.Title) == "" {
		return fmt.Errorf("module %s: empty title", m.ID)
	}
	if len(m.Owners) == 0 {
		return fmt.Errorf("module %s: no owners", m.ID)
	}
	for _, o := range m.Owners {
		if !strings.HasPrefix(o, "@") || len(o) < 2 {
			return fmt.Errorf("module %s: owner %q is not a GitHub handle", m.ID, o)
		}
	}
	for _, r := range append(slices.Clone(m.Requires), m.Uses...) {
		if r == m.ID || !idPattern.MatchString(r) {
			return fmt.Errorf("module %s: bad requirement %q", m.ID, r)
		}
	}
	if err := checkVerbs("session", m.Paths.SessionActions); err != nil {
		return fmt.Errorf("module %s: %w", m.ID, err)
	}
	if err := checkVerbs("chat", m.Paths.ChatActions); err != nil {
		return fmt.Errorf("module %s: %w", m.ID, err)
	}
	for _, env := range append(slices.Clone(m.HostEnv), m.NamespaceEnv...) {
		if !envPattern.MatchString(env) {
			return fmt.Errorf("module %s: env %q is not an env var name", m.ID, env)
		}
	}
	if err := checkLegacyCredentialKeys(m.LegacyCredentialKeys); err != nil {
		return fmt.Errorf("module %s: %w", m.ID, err)
	}
	if err := checkCredentialKinds(m.CredentialKinds); err != nil {
		return fmt.Errorf("module %s: %w", m.ID, err)
	}
	if err := checkSeams(m.Seams); err != nil {
		return fmt.Errorf("module %s: %w", m.ID, err)
	}
	if err := m.Agents.validate(); err != nil {
		return fmt.Errorf("module %s: %w", m.ID, err)
	}
	if err := validateHarnesses(m.Harnesses, m.Agents); err != nil {
		return fmt.Errorf("module %s: %w", m.ID, err)
	}
	if err := m.validateProfiles(); err != nil {
		return err
	}
	if err := m.validateCapabilities(); err != nil {
		return err
	}
	if err := m.validateShared(); err != nil {
		return err
	}
	if err := m.validateSettings(); err != nil {
		return err
	}
	return m.validatePaths()
}

func (m Manifest) validateProfiles() error {
	for i, p := range m.Profiles {
		if err := p.validate(m.ID); err != nil {
			return fmt.Errorf("module %s: %w", m.ID, err)
		}
		if slices.ContainsFunc(m.Profiles[:i], func(o Profile) bool { return o.Name == p.Name }) {
			return fmt.Errorf("module %s: profile %q is declared twice", m.ID, p.Name)
		}
	}
	return nil
}

func (m Manifest) validateCapabilities() error {
	for i, c := range m.Capabilities {
		if err := c.validate(m.ID); err != nil {
			return fmt.Errorf("module %s: %w", m.ID, err)
		}
		if slices.ContainsFunc(m.Capabilities[:i], func(o CapabilityRule) bool { return o.Capability == c.Capability }) {
			return fmt.Errorf("module %s: capability %s is declared twice", m.ID, c.Capability)
		}
		if c.Capability == m.ViewPermission() {
			return fmt.Errorf("module %s: capability %s is implicit; set Access.View", m.ID, c.Capability)
		}
	}
	for i, p := range m.Permissions {
		if err := p.validate(m.ID); err != nil {
			return fmt.Errorf("module %s: %w", m.ID, err)
		}
		twice := func(o PermissionRule) bool { return o.Permission == p.Permission }
		legacy := func(o CapabilityRule) bool { return o.Capability == p.Permission }
		if slices.ContainsFunc(m.Permissions[:i], twice) || slices.ContainsFunc(m.Capabilities, legacy) {
			return fmt.Errorf("module %s: permission %s is declared twice", m.ID, p.Permission)
		}
	}
	if m.Access.View != "" && !m.Access.View.Valid() {
		return fmt.Errorf("module %s: Access.View must be viewer, member or admin", m.ID)
	}
	declared := m.PermissionRules()
	for pattern, p := range m.Access.Routes {
		if !slices.ContainsFunc(declared, func(o PermissionRule) bool { return o.Permission == p }) {
			return fmt.Errorf("module %s: route %q needs %s, which it does not declare", m.ID, pattern, p)
		}
	}
	return nil
}

// ViewPermission is the module's implicit "<id>.view".
func (m Manifest) ViewPermission() Permission { return ViewPermissionOf(m.ID) }

// ViewPermissionOf is module id's implicit "<id>.view", which every one of its routes and actions needs.
func ViewPermissionOf(id string) Permission { return Permission(id + "." + ViewPermission) }

// PermissionRules is every permission the module declares: "<id>.view", Permissions, then each
// Capabilities entry with its MinRole as its default role (admin when it decides by Allow).
func (m Manifest) PermissionRules() []PermissionRule {
	view := m.Access.View
	if view == "" {
		view = RoleViewer
	}
	out := make([]PermissionRule, 0, 1+len(m.Permissions)+len(m.Capabilities))
	out = append(out, PermissionRule{Permission: m.ViewPermission(), Title: "Open " + m.Title, DefaultRole: view})
	out = append(out, m.Permissions...)
	for _, c := range m.Capabilities {
		def := c.MinRole
		if c.Allow != nil || !def.Valid() {
			def = RoleAdmin
		}
		out = append(out, PermissionRule{Permission: c.Capability, Title: string(c.Capability), DefaultRole: def})
	}
	return out
}

func (m Manifest) validatePaths() error {
	var seen []string
	for _, s := range surfaces {
		for _, p := range m.Paths.Of(s) {
			if err := checkPrefix(s, p); err != nil {
				return fmt.Errorf("module %s: %w", m.ID, err)
			}
			for _, q := range seen {
				if Covers(q, p) || Covers(p, q) {
					return fmt.Errorf("module %s: paths %s and %s overlap", m.ID, q, p)
				}
			}
			seen = append(seen, p)
		}
	}
	return nil
}

var (
	verbPattern = regexp.MustCompile(`^[a-z][a-z0-9]*(-[a-z0-9]+)*$`)
	envPattern  = regexp.MustCompile(`^[A-Z][A-Z0-9_]*$`)
)

func checkLegacyCredentialKeys(keys []string) error {
	for i, key := range keys {
		if err := checkLegacyCredentialKey(key); err != nil {
			return err
		}
		if slices.Contains(keys[:i], key) {
			return fmt.Errorf("legacy credential key %q is declared twice", key)
		}
	}
	return nil
}

func checkLegacyCredentialKey(key string) error {
	if !envPattern.MatchString(key) {
		return fmt.Errorf("legacy credential key %q: want an uppercase env-style key", key)
	}
	return nil
}

func checkVerbs(kind string, verbs []string) error {
	for i, v := range verbs {
		if !verbPattern.MatchString(v) {
			return fmt.Errorf("%s action %q: want lower-case words joined by '-'", kind, v)
		}
		if slices.Contains(verbs[:i], v) {
			return fmt.Errorf("%s action %q is declared twice", kind, v)
		}
	}
	return nil
}

func checkPrefix(s Surface, p string) error {
	root := surfaceRoots[s]
	switch {
	case !strings.HasPrefix(p, root) || len(p) == len(root):
		return fmt.Errorf("%s path %q must sit under %s", s, p, root)
	case strings.HasSuffix(p, "/") || strings.ContainsAny(p, "{}% \t\r\n") || strings.Contains(p, "//") || !isCleanPath(p):
		return fmt.Errorf("%s path %q: want a plain canonical prefix without a trailing slash, escapes or wildcards", s, p)
	case s.Root() == "/":
		return checkRootPrefix(s, p)
	}
	return nil
}

// isCleanPath reports whether p has no "." or ".." segments.
func isCleanPath(p string) bool {
	for seg := range strings.SplitSeq(p, "/") {
		if seg == "." || seg == ".." {
			return false
		}
	}
	return true
}

// Covers reports whether path is prefix itself or below it.
func Covers(prefix, path string) bool {
	return path == prefix || strings.HasPrefix(path, prefix+"/")
}

// SplitPattern splits a ServeMux pattern into its method ("" for any) and path.
func SplitPattern(pattern string) (method, path string) {
	if i := strings.IndexAny(pattern, " \t"); i >= 0 {
		return pattern[:i], strings.TrimLeft(pattern[i+1:], " \t")
	}
	return "", pattern
}

// CheckRoute reports whether pattern may be registered on surface s by this module.
func (m Manifest) CheckRoute(s Surface, pattern string) error {
	_, p := SplitPattern(pattern)
	if !strings.HasPrefix(p, "/") {
		return fmt.Errorf("module %s: %s pattern %q must be a path (no host)", m.ID, s, pattern)
	}
	if strings.ContainsAny(p, "%\r\n") || strings.Contains(p, "//") || !isCleanPath(p) {
		return fmt.Errorf("module %s: %s pattern %q must be a canonical path", m.ID, s, pattern)
	}
	prefixes := m.Paths.Of(s)
	if s == SurfacePage {
		prefixes = append(slices.Clone(prefixes), m.Paths.Dashboard...)
	}
	if slices.ContainsFunc(prefixes, func(prefix string) bool { return Covers(prefix, p) }) {
		return nil
	}
	return fmt.Errorf("module %s: %s pattern %q is outside its declared paths %v", m.ID, s, pattern, prefixes)
}

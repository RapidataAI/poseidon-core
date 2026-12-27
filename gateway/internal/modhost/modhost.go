// Package modhost runs the gateway's feature modules: it decides which are on, migrates
// their schemas, provisions them, and mounts their routes behind the core's per-surface
// auth. docs/design/modules.md is the contract it implements.
package modhost

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"reflect"
	"runtime/debug"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/RapidataAI/poseidon-core/gateway/internal/agentapi"
	"github.com/RapidataAI/poseidon-core/gateway/internal/agents"
	"github.com/RapidataAI/poseidon-core/gateway/internal/db"
	"github.com/RapidataAI/poseidon-core/gateway/internal/extpoints"
	"github.com/RapidataAI/poseidon-core/gateway/internal/hostroute"
	"github.com/RapidataAI/poseidon-core/gateway/internal/vesselhooks"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
	"github.com/RapidataAI/poseidon-core/pkg/obs"
	"github.com/RapidataAI/poseidon-core/pkg/sharedpolicy"
	"github.com/RapidataAI/poseidon-core/pkg/vcsbus"
)

// EnvEnabled lists the modules a deployment runs, as comma-separated ids; no other module runs.
const EnvEnabled = "POSEIDON_MODULES_ENABLED"

// Status is a module's state as /api/modules reports it.
type Status string

// The states a compiled-in module can be in.
const (
	StatusOK       Status = "ok"
	StatusDisabled Status = "disabled"
	StatusFailed   Status = "failed"
)

// Config is what the host is built from.
type Config struct {
	// Modules are the compiled-in modules, in registry order.
	Modules []moduleapi.Module
	Getenv  func(string) string
	Log     *slog.Logger
	// DB is the gateway database; nil or disabled leaves module DB() nil.
	DB      *db.DB
	Metrics *obs.GatewayMetrics
	// Saved is a module's settings rows by variable (modsettings.Store); nil has none.
	Saved func(module string) map[string]string
	// Misuse hears each bad read or row of a module's settings (moduleapi.SettingsSource), by its variable, and each
	// use of a seam its manifest does not declare, by the seam; nil logs each once.
	Misuse func(name string, err error)
}

// Services are the core services a module reaches through its Host. main builds them
// before Provision; a harness may leave one nil, and its fallback fails closed.
type Services struct {
	Spawner moduleapi.Spawner
	// Authz takes each running module's Manifest.Capabilities before any provisions through its
	// Register method (authz.Service); without one they stay unknown, so refused.
	Authz moduleapi.Authz
	Users moduleapi.Users

	// Tracked work and sessions: core's services, and the registries a module's hooks,
	// lister, overlays and actions go into; Provision seals both.
	Work          moduleapi.WorkPoint
	WorkHooks     *extpoints.WorkHooks
	Sessions      SessionCore
	SessionPoints *extpoints.Sessions
	// ChatPoints is the chat list's registry: overlays, retention keepers and chat actions.
	ChatPoints *extpoints.Chats
	// Channels carry each chat source to where it lives; Provision seals it.
	Channels *extpoints.Channels
	// Inbound brings a channel's turns into its chats; nil refuses every turn.
	Inbound moduleapi.InboundPoint
	// Inbox and chats: where modules add Inbox buckets, claim chat note kinds and
	// declare relays. A nil Chats is a private one that posts nothing.
	Inbox InboxRegistry
	Chats *agentapi.ChatPoint
	// Navigation is where modules add top-bar badges; nil drops them.
	Navigation NavigationRegistry

	// VCS events and cluster access: the bus modules subscribe and publish on, and the cluster.
	VCS     *vcsbus.Bus
	Cluster moduleapi.Cluster
	// Vessels are the hooks every vessel creation runs; nil keeps a module's to itself.
	Vessels *vesselhooks.Hooks
	// Vault is the secret vault scoped to one module; nil gives modules one that refuses.
	Vault func(module string) moduleapi.SecretVault
	// PersonCredentials scopes people's credential Secrets to one module's key prefix and legacy keys; nil refuses.
	PersonCredentials func(prefix string, legacyKeys ...string) moduleapi.PersonCredentials
	// CredentialPoints is GET /api/user/credentials' registry of module overlays.
	CredentialPoints *extpoints.Credentials
	// ChatAuthors, PackMCP and Secrets serve a module acting with a person's own account;
	// nil ones answer as core does without chats, packs or secrets.
	ChatAuthors moduleapi.ChatAuthors
	PackMCP     moduleapi.PackMCPIndex
	Secrets     moduleapi.SecretsResolver
	// Hosts take modules' host routes; nil keeps them to the host. Identity nil knows nobody.
	Hosts    *hostroute.Routes
	Identity moduleapi.Identity
	// Runners is the write-run runner's token check and run status; nil refuses every runner.
	Runners moduleapi.Runners
	// VCSProvider is core's PR tracking and roster, lent to a version-control provider module.
	VCSProvider VCSProviderCore
	// Person acts for a person outside a browser, through their dashboard gates; nil refuses everyone.
	Person moduleapi.PersonPoint
	// Conversations starts and binds conversation-only vessels; nil refuses every call.
	Conversations moduleapi.ConversationPoint
	// Agents is the registry core's spawn surfaces ask; nil gives modules a private one.
	Agents *agents.Registry
	// Keys sends a module's request with a stored key it never sees; nil refuses every send.
	Keys KeySender
	// Fanout relays modules' live events to the other replicas; nil relays nothing.
	Fanout moduleapi.Fanout
	// Memory is people's auto-memory; nil holds none and refuses every write.
	Memory moduleapi.MemoryPoint
}

// Host owns every compiled-in module for one gateway process.
type Host struct {
	cfg   Config
	svc   Services
	order []*module // Requires first; ties keep registry order
	byID  map[string]*module
	notes *agentapi.ActionNotes
	// searchPath is the last SetModuleSearchPath outcome; nil when it never ran.
	searchPath error
	// resolver is the module that answers ResolvePRs, nil when none does.
	resolver atomic.Pointer[prResolver]
	// prOpener is the module that claimed OpenPRs (or pre-claimed via Manifest.VCSProvider), nil when none did.
	prOpener       atomic.Pointer[prOpenerReg]
	viewerRoles    atomic.Pointer[prViewerRolesReg]
	vcsMu          sync.RWMutex
	hints          []hintsReg
	workloadTokens []workloadTokenReg
	unknownEnabled []string
	// services are what provisioned modules offered (ServicePoint), by name.
	services map[string]any
	// serviceOwners maps each primary non-shared offer name to the module that offered it.
	serviceOwners map[string]*module
	// sharedOffers holds each shared name's offers until electShared picks one.
	sharedOffers map[string][]sharedOffer
	// sharedOwners maps each elected shared service name to the module that holds it.
	sharedOwners map[string]*module
	sealed       bool
	migrated     bool

	// A crashed worker restarts after restartMin, doubling to restartMax; a run that
	// lasted restartMax starts the backoff over.
	restartMin, restartMax time.Duration

	workersMu    sync.Mutex
	workersWG    *sync.WaitGroup
	drainTimeout time.Duration

	migMu      sync.Mutex
	migFetchMu sync.Mutex
	migCached  map[string]MigrationState
	migUntil   time.Time
}

type fanoutSub struct {
	topic string
	fn    func(key string, payload []byte)
}

type module struct {
	mod     moduleapi.Module
	man     moduleapi.Manifest
	index   int
	enabled bool
	// settings is what each snapshot of its settings is built from.
	settings        moduleapi.SettingsSource
	undeclaredSeams sync.Map // of moduleapi.Seam, each logged once
	failed          atomic.Bool
	// migrateErr is what /health shows for a module whose migration failed: a baseline refusal as
	// is, any other error only as a pointer to the logs (its text may quote rows).
	migrateErr atomic.Pointer[string]
	sealed     bool
	live       atomic.Bool
	routes     []route
	workers    []worker
	work       workContrib
	// inbox, kinds and relays hold what Provision registered until it returns nil.
	inbox      []moduleapi.InboxSource
	nav        []moduleapi.NavigationSource
	kinds      []string
	relays     []pendingRelay
	fanoutSubs []fanoutSub
	// usedServices records service names this module retrieved via Services().Use.
	usedServices []string
	// vcsDown silences the module's VCS subscriptions once it failed.
	vcsDown atomic.Bool
	// resolver holds the module's PR resolver until Provision returns nil.
	resolver moduleapi.PRResolver
	// prOpener holds the module's PR opener until Provision returns nil.
	prOpener moduleapi.PROpener
	// hints, workloadTokens and viewerRoles hold pending registrations until Provision returns nil.
	hints          []moduleapi.PRHintsFunc
	workloadTokens []moduleapi.WorkloadTokenSource
	viewerRoles    moduleapi.PRViewerRoles
	// offers hold what it offered other modules until Provision returns nil.
	offers map[string]any
	// channel holds the source it claimed until Provision returns nil.
	channel *pendingChannel
}

type worker struct {
	name string
	run  func(ctx context.Context)
}

func (m *module) isFailed() bool { return m.failed.Load() }

func (m *module) status() Status {
	switch {
	case !m.enabled:
		return StatusDisabled
	case m.isFailed():
		return StatusFailed
	}
	return StatusOK
}

// New resolves which compiled-in modules are on. It fails on an invalid or duplicate
// manifest, paths two modules share, or a Requires cycle; an unknown id in the env is
// only logged. A path that reaches a core route fails that module in Mount instead.
func New(cfg Config) (*Host, error) {
	if cfg.Getenv == nil {
		cfg.Getenv = func(string) string { return "" }
	}
	if cfg.Log == nil {
		cfg.Log = slog.Default()
	}
	h := &Host{cfg: cfg, byID: map[string]*module{}, restartMin: time.Second, restartMax: time.Minute}
	all := make([]*module, 0, len(cfg.Modules))
	for i, mod := range cfg.Modules {
		man := mod.Manifest()
		if err := man.Validate(); err != nil {
			return nil, err
		}
		if _, dup := h.byID[man.ID]; dup {
			return nil, fmt.Errorf("module %s is compiled in twice", man.ID)
		}
		m := &module{mod: mod, man: man, index: i}
		m.settings = settingsSource(man, cfg.Getenv, cfg.Log)
		m.settings.Provisioning = func() bool { return !m.sealed }
		if cfg.Saved != nil {
			m.settings.Saved = func() map[string]string { return cfg.Saved(man.ID) }
		}
		if cfg.Misuse != nil {
			m.settings.Report = cfg.Misuse
		}
		h.byID[man.ID] = m
		all = append(all, m)
	}
	if err := checkOverlaps(all); err != nil {
		return nil, err
	}
	if err := checkAgentOverlaps(all); err != nil {
		return nil, err
	}
	if err := checkProfileOverlaps(all); err != nil {
		return nil, err
	}
	if err := checkLegacyCredentialKeyOverlaps(all); err != nil {
		return nil, err
	}
	if err := checkSettingOverlaps(all); err != nil {
		return nil, err
	}
	if _, err := sharedpolicy.ParseOrgConfig("", SharedCatalog(cfg.Modules)); err != nil {
		return nil, err
	}
	order, err := bootOrder(all, h.byID)
	if err != nil {
		return nil, err
	}
	h.order = order
	h.resolve()
	return h, nil
}

// settingsSource reads man's settings from getenv and logs each bad read once.
func settingsSource(man moduleapi.Manifest, getenv func(string) string, log *slog.Logger) moduleapi.SettingsSource {
	var seen sync.Map
	return moduleapi.SettingsSource{Manifest: man, Getenv: getenv, Report: func(env string, err error) {
		if _, dup := seen.LoadOrStore(err.Error(), true); !dup {
			log.Error("modules: bad setting", "module", man.ID, "env", env, "error", err)
		}
	}}
}

// PreflightGetenv is the getenv man's moduleapi.Preflighter reads through: its Host.Getenv before there is a Host.
func PreflightGetenv(man moduleapi.Manifest, getenv func(string) string, log *slog.Logger) func(string) string {
	src := settingsSource(man, getenv, log)
	src.Provisioning = func() bool { return true }
	return moduleapi.NewSettings(src).Getenv
}

func (m *module) snapshot() *moduleapi.DeclaredSettings { return moduleapi.NewSettings(m.settings) }

// checkSettingOverlaps refuses two modules declaring one variable differently, which would give it two defaults, or
// both as editable, which would give it two saved values.
func checkSettingOverlaps(all []*module) error {
	type declared struct {
		module  string
		setting moduleapi.Setting
	}
	seen := map[string]declared{}
	for _, m := range all {
		for _, s := range m.man.Settings {
			prev, dup := seen[s.Env]
			if dup && (!prev.setting.Agrees(s) || s.Editable) {
				return fmt.Errorf("modules %s and %s declare setting %s differently, or both editable", prev.module, m.man.ID, s.Env)
			}
			if !dup || s.InHelm() {
				seen[s.Env] = declared{m.man.ID, s}
			}
		}
	}
	return nil
}

func (h *Host) resolve() {
	enabled := idList(h.cfg.Getenv(EnvEnabled))
	for _, id := range enabled {
		if h.byID[id] == nil {
			h.unknownEnabled = append(h.unknownEnabled, id)
			h.cfg.Log.Warn("modules: ignoring an id no module compiled into this gateway has", "module", id)
		}
	}
	if len(enabled) == 0 && len(h.order) > 0 {
		h.cfg.Log.Warn("modules: " + EnvEnabled + " lists no module, so none runs; list the ids to run there " +
			"(Helm: modules.<id>.enabled: true)")
	}
	for _, m := range h.order {
		listed := slices.Contains(enabled, m.man.ID)
		m.enabled = listed
		for _, req := range m.man.Requires {
			if r := h.byID[req]; m.enabled && (r == nil || !r.enabled) {
				h.cfg.Log.Warn("modules: switched off because a module it requires is off", "module", m.man.ID, "requires", req)
				m.enabled = false
			}
		}
		// Pre-claim OpenPRs before Migrate/Provision so a failing VCSProvider module fails closed (503).
		if listed && m.man.VCSProvider && h.prOpener.Load() == nil {
			h.prOpener.Store(&prOpenerReg{m: m})
			if !m.enabled {
				m.vcsDown.Store(true)
			}
		}
		h.cfg.Log.Info("modules: resolved", "module", m.man.ID, "enabled", m.enabled)
	}
}

func idList(raw string) []string {
	var out []string
	for f := range strings.SplitSeq(raw, ",") {
		if f = strings.TrimSpace(f); f != "" {
			out = append(out, f)
		}
	}
	return out
}

// bootOrder sorts modules so each comes after what it requires; a cycle is an error.
func bootOrder(all []*module, byID map[string]*module) ([]*module, error) {
	const (
		unvisited = iota
		visiting
		done
	)
	state := map[*module]int{}
	order := make([]*module, 0, len(all))
	var visit func(m *module, path []string) error
	visit = func(m *module, path []string) error {
		switch state[m] {
		case done:
			return nil
		case visiting:
			return fmt.Errorf("modules require each other in a cycle: %s", strings.Join(append(path, m.man.ID), " -> "))
		}
		state[m] = visiting
		for _, req := range append(slices.Clone(m.man.Requires), m.man.Uses...) {
			if r := byID[req]; r != nil {
				if err := visit(r, append(path, m.man.ID)); err != nil {
					return err
				}
			}
		}
		state[m] = done
		order = append(order, m)
		return nil
	}
	for _, m := range all {
		if err := visit(m, nil); err != nil {
			return nil, err
		}
	}
	return order, nil
}

func checkOverlaps(all []*module) error {
	type owned struct{ id, path string }
	var seen []owned
	for _, m := range all {
		for _, s := range moduleapi.Surfaces() {
			for _, p := range m.man.Paths.Of(s) {
				for _, o := range seen {
					if o.id != m.man.ID && (moduleapi.Covers(o.path, p) || moduleapi.Covers(p, o.path)) {
						return fmt.Errorf("modules %s and %s both serve %s", o.id, m.man.ID, p)
					}
				}
				seen = append(seen, owned{m.man.ID, p})
			}
		}
	}
	return nil
}

func checkProfileOverlaps(all []*module) error {
	seen := map[string]string{}
	for _, m := range all {
		for _, p := range m.man.Profiles {
			if prev, dup := seen[p.Name]; dup {
				return fmt.Errorf("modules %s and %s both declare profile %q", prev, m.man.ID, p.Name)
			}
			seen[p.Name] = m.man.ID
		}
	}
	return nil
}

func checkLegacyCredentialKeyOverlaps(all []*module) error {
	seen := map[string]string{}
	for _, m := range all {
		for _, key := range m.man.LegacyCredentialKeys {
			if prev, dup := seen[key]; dup {
				return fmt.Errorf("modules %s and %s both declare legacy credential key %q", prev, m.man.ID, key)
			}
			seen[key] = m.man.ID
		}
	}
	return checkCredentialKindOverlaps(all, seen)
}

// checkCredentialKindOverlaps refuses two modules declaring one credential kind, env key or status key, and
// a kind's env key that a module also reads as a legacy key (legacy maps each such key to its module).
func checkCredentialKindOverlaps(all []*module, legacy map[string]string) error {
	seen := map[string]string{}
	for _, m := range all {
		for _, k := range m.man.CredentialKinds {
			if prev, dup := legacy[k.EnvKey]; dup {
				return fmt.Errorf("module %s's credential kind %s stores %q, which module %s reads as a legacy key",
					m.man.ID, k.Kind, k.EnvKey, prev)
			}
			for _, name := range append([]string{"kind " + k.Kind, "env key " + k.EnvKey}, k.JSONKeys()...) {
				if prev, dup := seen[name]; dup && prev != m.man.ID {
					return fmt.Errorf("modules %s and %s both declare credential %s", prev, m.man.ID, name)
				}
				seen[name] = m.man.ID
			}
		}
	}
	return nil
}

// CredentialKinds are the credential kinds of every compiled-in module, in boot order: a key stays readable,
// storable and reported while its module is off, as a module's data does.
func (h *Host) CredentialKinds() []moduleapi.CredentialKind {
	var out []moduleapi.CredentialKind
	for _, m := range h.order {
		out = append(out, m.man.CredentialKinds...)
	}
	return out
}

// Migrate applies each enabled module's migrations in boot order, then points the
// gateway role's search_path at every compiled-in module schema. A module whose
// migrations fail is marked failed; the gateway keeps booting. A harness host built
// without a database migrates nothing.
func (h *Host) Migrate(ctx context.Context) {
	if h.cfg.DB == nil {
		return
	}
	var schemas []string
	for _, m := range h.order {
		if m.man.Migrations == nil {
			continue
		}
		schemas = append(schemas, m.man.Schema())
		if !m.enabled || h.requiresFailed(m) {
			continue
		}
		migrate := h.cfg.DB.MigrateSchema
		if shippedByCore(m.mod) {
			migrate = h.cfg.DB.MigrateCoreSchema
		}
		if err := migrate(ctx, m.man.Schema(), m.man.Migrations); err != nil {
			msg := "migrate failed; see the gateway logs"
			if refusal := (*db.BaselineRefusal)(nil); errors.As(err, &refusal) {
				msg = refusal.Error()
			}
			m.migrateErr.Store(&msg)
			h.fail(m, "migrate", err)
		}
	}
	slices.Sort(schemas)
	if len(schemas) > 0 {
		h.migrated = true
		if h.searchPath = h.cfg.DB.SetModuleSearchPath(ctx, schemas); h.searchPath != nil {
			h.cfg.Log.Error("modules: setting the role's search_path failed", "schemas", schemas, "error", h.searchPath)
		}
	}
}

// SearchPathState is "" when Migrate set no search_path, "ok", or "failed" (unqualified names
// then miss the moved tables; Migrate logged why).
func (h *Host) SearchPathState() string {
	switch {
	case !h.migrated:
		return ""
	case h.searchPath != nil:
		return "failed"
	}
	return "ok"
}

// Provision calls each enabled module's Provision in boot order, handing it svc. Routes,
// workers and feature and session contributions take effect only if it returns nil.
func (h *Host) Provision(ctx context.Context, svc Services) {
	if svc.WorkHooks == nil {
		svc.WorkHooks = extpoints.NewWorkHooks()
	}
	if svc.SessionPoints == nil {
		svc.SessionPoints = extpoints.NewSessions(nil, nil)
	}
	if svc.ChatPoints == nil {
		svc.ChatPoints = extpoints.NewChats(nil, nil)
	}
	if svc.CredentialPoints == nil {
		var keys []string
		for _, k := range h.CredentialKinds() {
			keys = append(keys, k.JSONKeys()...)
		}
		svc.CredentialPoints = extpoints.NewCredentials(keys)
	}
	if svc.Channels == nil {
		svc.Channels = extpoints.NewChannels()
	}
	h.svc = svc
	if h.svc.Chats == nil {
		h.svc.Chats = &agentapi.ChatPoint{}
	}
	if h.svc.Agents == nil {
		h.svc.Agents = agents.New()
	}
	for _, m := range h.order {
		if m.enabled && !m.isFailed() {
			if err := m.man.CheckSettings(h.cfg.Getenv); err != nil {
				h.fail(m, "settings", err)
			}
		}
	}
	h.declareAgents()
	h.checkLegacyKeys()
	h.declareCapabilities()
	for _, m := range h.order {
		if !m.enabled || m.isFailed() {
			continue
		}
		if h.requiresFailed(m) {
			h.fail(m, "provision", errors.New("a module it requires failed"))
			continue
		}
		err := h.provision(ctx, m)
		m.sealed = true
		if err == nil {
			h.warnUnmatchedShared(m)
			err = h.commitAll(m)
		}
		if err != nil {
			m.routes, m.workers, m.work, m.channel, m.fanoutSubs, m.hints, m.workloadTokens = nil, nil, workContrib{}, nil, nil, nil, nil
			h.fail(m, "provision", err)
		}
	}
	h.sealWork()
}

// commitAll commits every staged contribution of m, catching any panic (for example in
// InboxSource.Bucket) so a buggy module fails on its own without aborting gateway boot.
func (h *Host) commitAll(m *module) (err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("commit panic: %v\n%s", r, debug.Stack())
		}
	}()
	if err = checkOffers(m); err != nil {
		return err
	}
	if err = h.commitWork(m); err != nil {
		return err
	}
	if err = h.commitChats(m); err != nil {
		return err
	}
	if err = h.commitInbox(m); err != nil {
		return err
	}
	if err = h.commitNavigation(m); err != nil {
		return err
	}
	if err = h.commitResolver(m); err != nil {
		return err
	}
	if err = h.commitPROpener(m); err != nil {
		return err
	}
	if err = h.commitWorkloadTokens(m); err != nil {
		return err
	}
	h.commitHints(m)
	if err = h.commitViewerRoles(m); err != nil {
		return err
	}
	if err = h.commitChannel(m); err != nil {
		return err
	}
	h.commitServices(m)
	return nil
}

// Seal finalizes shared-service election, seals sealable offered services, cascades any
// late seal failures to dependent modules, and activates fanout subscriptions.
func (h *Host) Seal() {
	if h.sealed {
		return
	}
	h.sealed = true
	for {
		before := h.failedCount()
		h.electShared()
		h.sealServices()
		h.cascadeSealFailures()
		if h.failedCount() == before {
			h.auditServices()
			h.cascadeSealFailures()
		}
		if h.failedCount() == before {
			break
		}
	}
	h.sharedOffers = nil
	if sealer, ok := h.svc.Authz.(interface{ Seal() }); ok {
		sealer.Seal()
	}
	h.activateFanout()
}

func (h *Host) failedCount() int {
	n := 0
	for _, m := range h.order {
		if m.isFailed() {
			n++
		}
	}
	return n
}

func (h *Host) cascadeSealFailures() {
	for {
		progressed := false
		for _, m := range h.order {
			if m.status() == StatusOK && (h.requiresFailed(m) || h.usedServiceFailed(m)) {
				h.fail(m, "seal", errors.New("a module it depends on failed"))
				h.stubHosts(m)
				progressed = true
			}
		}
		if !progressed {
			return
		}
	}
}

type capabilityRegistry interface {
	Register(module string, rules []moduleapi.CapabilityRule) error
}

type capabilityWithdrawer interface {
	Withdraw(module string)
}

// declareCapabilities registers every enabled module's own capabilities with core's policy;
// one that collides with core's or another module's fails the module.
func (h *Host) declareCapabilities() {
	for _, m := range h.order {
		if !m.enabled || m.isFailed() {
			continue
		}
		reg, ok := h.svc.Authz.(capabilityRegistry)
		if !ok {
			if len(m.man.Capabilities)+len(m.man.Permissions) > 0 {
				h.cfg.Log.Warn("modules: no role policy takes capabilities; they are refused", "module", m.man.ID)
			}
			continue
		}
		if err := reg.Register(m.man.ID, capabilityRules(m.man)); err != nil {
			h.fail(m, "provision", err)
		}
	}
}

// capabilityRules is every permission man declares as the policy's rules: its Capabilities as they are,
// the implicit view and its Permissions held from their default role up.
func capabilityRules(man moduleapi.Manifest) []moduleapi.CapabilityRule {
	out := slices.Clone(man.Capabilities)
	for _, p := range man.PermissionRules() {
		if !slices.ContainsFunc(man.Capabilities, func(c moduleapi.CapabilityRule) bool { return c.Capability == p.Permission }) {
			out = append(out, moduleapi.CapabilityRule{Capability: p.Permission, MinRole: p.DefaultRole})
		}
	}
	return out
}

// EnabledManifests are the manifests of every module switched on, in registry order.
func (h *Host) EnabledManifests() []moduleapi.Manifest {
	out := []moduleapi.Manifest{}
	for _, m := range h.byRegistry() {
		if m.enabled {
			out = append(out, m.man)
		}
	}
	return out
}

func (h *Host) withdrawCapabilities(m *module) {
	if reg, ok := h.svc.Authz.(capabilityWithdrawer); ok {
		reg.Withdraw(m.man.ID)
	}
}

type sealableService interface {
	Seal(failedModules ...string)
}

type credentialAuditor interface {
	AuditCredentials(log *slog.Logger)
}

func (h *Host) sealableOwners() map[string]*module {
	owners := maps.Clone(h.serviceOwners)
	if owners == nil {
		owners = map[string]*module{}
	}
	for name, owner := range h.sharedOwners {
		if _, exists := owners[name]; !exists {
			owners[name] = owner
		}
	}
	return owners
}

// sealServices seals every surviving sealable module service (both primary and elected shared
// offers) once Mount has settled which modules survived.
func (h *Host) sealServices() {
	var failed []string
	for _, m := range h.order {
		if m.isFailed() {
			failed = append(failed, m.man.ID)
		}
	}
	owners := h.sealableOwners()
	seen := map[any]bool{}
	for _, name := range slices.Sorted(maps.Keys(owners)) {
		svc := h.services[name]
		s, ok := svc.(sealableService)
		if !ok {
			continue
		}
		isPtr := reflect.ValueOf(svc).Kind() == reflect.Pointer
		if isPtr && seen[svc] {
			continue
		}
		if isPtr {
			seen[svc] = true
		}
		if err := h.sealOne(s, failed); err != nil {
			if owner := owners[name]; owner != nil && !owner.isFailed() {
				h.fail(owner, "seal", err)
				h.stubHosts(owner)
			}
		}
	}
}

func (h *Host) auditServices() {
	owners := h.sealableOwners()
	seen := map[any]bool{}
	for _, name := range slices.Sorted(maps.Keys(owners)) {
		svc := h.services[name]
		s, ok := svc.(credentialAuditor)
		if !ok {
			continue
		}
		isPtr := reflect.ValueOf(svc).Kind() == reflect.Pointer
		if isPtr && seen[svc] {
			continue
		}
		if isPtr {
			seen[svc] = true
		}
		if err := h.auditOne(s); err != nil {
			if owner := owners[name]; owner != nil && !owner.isFailed() {
				h.fail(owner, "seal", err)
				h.stubHosts(owner)
			}
		}
	}
}

func (h *Host) sealOne(s sealableService, failed []string) (err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("seal panic: %v\n%s", r, debug.Stack())
		}
	}()
	s.Seal(failed...)
	return nil
}

func (h *Host) auditOne(s credentialAuditor) (err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("audit panic: %v\n%s", r, debug.Stack())
		}
	}()
	s.AuditCredentials(h.cfg.Log)
	return nil
}

// provision turns a panic, a registration mistake included, into that module's failure.
func (h *Host) provision(ctx context.Context, m *module) (err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("panic: %v\n%s", r, debug.Stack())
		}
	}()
	return m.mod.Provision(ctx, &moduleHost{h: h, m: m})
}

func (h *Host) requiresFailed(m *module) bool {
	visited := map[string]bool{}
	var walk func(cur *module) bool
	walk = func(cur *module) bool {
		for _, req := range cur.man.Requires {
			if visited[req] {
				continue
			}
			visited[req] = true
			r := h.byID[req]
			if r == nil {
				continue
			}
			if r.isFailed() || walk(r) {
				return true
			}
		}
		return false
	}
	return walk(m)
}

func (h *Host) fail(m *module, stage string, err error) {
	m.failed.Store(true)
	m.live.Store(false)
	m.vcsDown.Store(true)
	h.cfg.Metrics.RecordModuleFailed(context.Background(), m.man.ID, stage)
	h.withdrawCapabilities(m)
	h.withdrawServices(m)
	h.withdrawInbox(m)
	h.withdrawNavigation(m)
	h.svc.Chats.Withdraw(m.man.ID)
	h.svc.SessionPoints.Withdraw(m.man.ID)
	h.svc.ChatPoints.Withdraw(m.man.ID)
	h.svc.CredentialPoints.Withdraw(m.man.ID)
	h.svc.WorkHooks.Withdraw(m.man.ID)
	h.svc.Channels.Withdraw(m.man.ID)
	h.withdrawResolver(m)
	h.failPROpener(m)
	h.withdrawViewerRoles(m)
	h.svc.Vessels.Withdraw(m.man.ID)
	h.svc.Hosts.Withdraw(m.man.ID)
	h.svc.Agents.Withdraw(m.man.ID)
	h.cfg.Log.Error("modules: module failed; its routes answer 503", "module", m.man.ID, "stage", stage, "error", err)
}

// StartWorkers runs every provisioned module's workers until ctx ends, restarting one
// that panics or returns early. It returns a wait function bound to this generation (including
// any earlier generation that did not finish draining before the timeout).
func (h *Host) StartWorkers(ctx context.Context) func() {
	h.workersMu.Lock()
	defer h.workersMu.Unlock()
	var carryPrev *sync.WaitGroup
	if prev := h.workersWG; prev != nil {
		timeout := h.drainTimeout
		if timeout <= 0 {
			timeout = 15 * time.Second
		}
		done := make(chan struct{})
		go func() {
			prev.Wait()
			close(done)
		}()
		timer := time.NewTimer(timeout)
		select {
		case <-done:
			timer.Stop()
		case <-ctx.Done():
			timer.Stop()
			return func() { prev.Wait() }
		case <-timer.C:
			carryPrev = prev
			h.cfg.Log.Warn("modules: prior worker generation did not finish draining before starting next", "timeout", timeout)
		}
	}
	if ctx.Err() != nil {
		if carryPrev != nil {
			return func() { carryPrev.Wait() }
		}
		return func() {}
	}
	wg := &sync.WaitGroup{}
	if carryPrev != nil {
		wg.Go(carryPrev.Wait)
	}
	h.workersWG = wg
	for _, m := range h.order {
		if m.status() != StatusOK {
			continue
		}
		for _, w := range m.workers {
			log := h.cfg.Log.With("module", m.man.ID, "worker", w.name)
			run := w.run
			wg.Go(func() {
				h.supervise(ctx, log, run)
			})
		}
	}
	return wg.Wait
}

// WaitWorkers waits for the current worker generation started by StartWorkers to exit.
func (h *Host) WaitWorkers() {
	h.workersMu.Lock()
	wg := h.workersWG
	h.workersMu.Unlock()
	if wg != nil {
		wg.Wait()
	}
}

func (h *Host) supervise(ctx context.Context, log *slog.Logger, run func(context.Context)) {
	backoff := h.restartMin
	for {
		if ctx.Err() != nil {
			return
		}
		started := time.Now()
		crash, stack := runOnce(ctx, run)
		if ctx.Err() != nil {
			return
		}
		if time.Since(started) >= h.restartMax {
			backoff = h.restartMin
		}
		if crash != nil {
			log.Error("modules: worker panicked; restarting", "panic", crash, "after", backoff, "stack", string(stack))
		} else {
			log.Error("modules: worker returned before the gateway stopped; restarting", "after", backoff)
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(backoff):
		}
		backoff = min(2*backoff, h.restartMax)
	}
}

func runOnce(ctx context.Context, run func(context.Context)) (crash any, stack []byte) {
	defer func() {
		if crash = recover(); crash != nil {
			stack = debug.Stack()
		}
	}()
	run(ctx)
	return nil, nil
}

const migrationStatesTTL = time.Minute

// MigrationStates reports each enabled module's migration stream for /health.
// Clean results are cached for migrationStatesTTL so probes do not run ~35 schema queries each.
func (h *Host) MigrationStates(ctx context.Context) map[string]MigrationState {
	if h.cfg.DB == nil {
		return nil
	}
	h.migMu.Lock()
	if h.migCached != nil && time.Now().Before(h.migUntil) {
		cached := maps.Clone(h.migCached)
		h.migMu.Unlock()
		return cached
	}
	h.migMu.Unlock()

	h.migFetchMu.Lock()
	defer h.migFetchMu.Unlock()
	h.migMu.Lock()
	if h.migCached != nil && time.Now().Before(h.migUntil) {
		cached := maps.Clone(h.migCached)
		h.migMu.Unlock()
		return cached
	}
	h.migMu.Unlock()

	out := map[string]MigrationState{}
	clean := true
	for _, m := range h.byRegistry() {
		if !m.enabled || m.man.Migrations == nil {
			continue
		}
		state, err := h.cfg.DB.SchemaHealth(ctx, m.man.Schema())
		out[m.man.ID] = MigrationState{MigrationState: state}
		if msg := m.migrateErr.Load(); msg != nil {
			out[m.man.ID] = MigrationState{MigrationState: state, Error: *msg}
			clean = false
		} else if err != nil {
			h.cfg.Log.Warn("modules: reading the migration state failed", "module", m.man.ID, "error", err)
			out[m.man.ID] = MigrationState{Error: "schema check failed; see the gateway logs"}
			clean = false
		} else if state.Dirty {
			clean = false
		}
	}
	if clean {
		h.migMu.Lock()
		h.migCached = maps.Clone(out)
		h.migUntil = time.Now().Add(migrationStatesTTL)
		h.migMu.Unlock()
	}
	return out
}

// MigrationState is one module's stream as /health shows it.
type MigrationState struct {
	db.MigrationState
	Error string `json:"error,omitempty"`
}

// UnknownEnabled lists module ids named in POSEIDON_MODULES_ENABLED that are not compiled in.
func (h *Host) UnknownEnabled() []string {
	return slices.Clone(h.unknownEnabled)
}

// EnabledIDs lists the modules switched on, failed ones included, in registry order.
func (h *Host) EnabledIDs() []string {
	ids := []string{}
	for _, m := range h.byRegistry() {
		if m.enabled {
			ids = append(ids, m.man.ID)
		}
	}
	return ids
}

// RunningIDs lists the enabled modules currently healthy (StatusOK), in registry order.
func (h *Host) RunningIDs() []string {
	ids := []string{}
	for _, m := range h.byRegistry() {
		if m.status() == StatusOK {
			ids = append(ids, m.man.ID)
		}
	}
	return ids
}

// FailedIDs lists the enabled modules that failed boot, in registry order.
func (h *Host) FailedIDs() []string {
	ids := []string{}
	for _, m := range h.byRegistry() {
		if m.status() == StatusFailed {
			ids = append(ids, m.man.ID)
		}
	}
	return ids
}

func (h *Host) byRegistry() []*module {
	out := slices.Clone(h.order)
	slices.SortFunc(out, func(a, b *module) int { return a.index - b.index })
	return out
}

// ProfileOwner is a running module's vessel profile with the module that declares it.
type ProfileOwner struct {
	Module, Title string
	Profile       moduleapi.Profile
}

// ProfileOwners are the vessel profiles of every running module, in registry order.
func (h *Host) ProfileOwners() []ProfileOwner {
	var out []ProfileOwner
	for _, m := range h.byRegistry() {
		if m.enabled && !m.isFailed() {
			for _, p := range m.man.Profiles {
				out = append(out, ProfileOwner{Module: m.man.ID, Title: m.man.Title, Profile: p})
			}
		}
	}
	return out
}

// Profiles are the vessel profiles of every running module.
func (h *Host) Profiles() []moduleapi.Profile {
	owners := h.ProfileOwners()
	out := make([]moduleapi.Profile, 0, len(owners))
	for _, o := range owners {
		out = append(out, o.Profile)
	}
	return out
}

// Profile is the vessel profile named name, while the module declaring it runs.
func (h *Host) Profile(name string) (moduleapi.Profile, bool) {
	for _, m := range h.order {
		if !m.enabled || m.isFailed() {
			continue
		}
		if i := slices.IndexFunc(m.man.Profiles, func(p moduleapi.Profile) bool { return p.Name == name }); i >= 0 {
			return m.man.Profiles[i], true
		}
	}
	return moduleapi.Profile{}, false
}

// VesselParts are the vessel images of every running module, by module id.
func (h *Host) VesselParts() map[string]moduleapi.VesselPart {
	out := map[string]moduleapi.VesselPart{}
	for _, m := range h.order {
		if m.enabled && !m.isFailed() && m.man.Vessel != nil {
			out[m.man.ID] = *m.man.Vessel
		}
	}
	return out
}

// SharedCatalog is every setting the shared-vessel policy knows: core's, then each compiled module's, on or off.
func SharedCatalog(mods []moduleapi.Module) []sharedpolicy.Capability {
	out := sharedpolicy.CoreCapabilities()
	for _, m := range mods {
		out = append(out, m.Manifest().SharedCatalog()...)
	}
	return out
}

// SharedCapabilities lists the shared-vessel settings the enabled modules declare, in registry order.
func (h *Host) SharedCapabilities() []sharedpolicy.Capability {
	out := []sharedpolicy.Capability{}
	for _, m := range h.byRegistry() {
		if m.enabled {
			out = append(out, m.man.SharedCatalog()...)
		}
	}
	return out
}

// coreModules is where core's own modules compile from: only their streams were cut to a baseline.
const coreModules = "github.com/RapidataAI/poseidon-core/gateway/modules/"

// shippedByCore reports whether mod is one of core's own modules.
func shippedByCore(mod moduleapi.Module) bool {
	t := reflect.TypeOf(mod)
	for t != nil && t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	return t != nil && strings.HasPrefix(t.PkgPath(), coreModules)
}

// Package writerunsapi is the capability registry and provider contract offered by the write-runs
// module. Deployment modules register custom capabilities (e.g. minted tokens, scoped grants)
// during Provision; modhost seals the registry and audits credentials once every module provisions.
package writerunsapi

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"

	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
	"github.com/RapidataAI/poseidon-core/pkg/runspec"
)

// ServiceName is what the write-runs module offers its *Registry under.
const ServiceName = ModuleID + ".registry"

// ModuleID is the write-runs module's id, for Manifest.Requires and Uses.
const ModuleID = "write-runs"

// Offer publishes the write-runs module's *Registry, from its Provision.
func Offer(services moduleapi.ServicePoint, r *Registry) { service.Offer(services, r) }

var service = moduleapi.ServiceKey[*Registry]{Name: ServiceName}

// Use returns the write-runs module's *Registry from services; ok is false while write-runs is off.
func Use(services moduleapi.ServicePoint) (*Registry, bool) { return service.Use(services) }

// Built-in core capability name. All other capabilities are registered as Providers.
const CapNoop = "noop"

// DefaultCredentialsDir is where the chart projects per-capability write secrets.
const DefaultCredentialsDir = "/etc/poseidon/run-credentials"

// Severity levels for AccessGrantView sorting and emphasis in the approval UI.
const (
	SeverityRead        = "read"
	SeverityWrite       = "write"
	SeverityDestructive = "destructive"
)

// ScopeMode says whether a capability string must carry a "->scope" qualifier.
type ScopeMode int

const (
	ScopeNone ScopeMode = iota
	ScopeRequired
)

// Definition describes one capability: what it is for, what it must never do, and its credentials.
type Definition struct {
	Name              string
	Scope             ScopeMode
	Phase             int
	Summary           string
	NeverDoes         string
	EnvKeys           []string
	ScopeAllowlistEnv string
	Minted            bool
	ScopePattern      *regexp.Regexp
	// GrantKinds lists the AccessGrant kinds this capability accepts. Exclusive per provider.
	GrantKinds []string
}

var noopDefinition = Definition{
	Name:      CapNoop,
	Scope:     ScopeNone,
	Phase:     0,
	Summary:   "prove the loop end-to-end",
	NeverDoes: "write anything",
}

type noopProvider struct {
	BaseProvider
	credentialsDir string
}

func (noopProvider) Catalog() []ProviderCapability {
	return []ProviderCapability{{Definition: noopDefinition, Available: true}}
}

func (p noopProvider) Resolve(_ context.Context, _ moduleapi.Person, _ []Ref, _ []runspec.AccessGrant) (Resolved, error) {
	env := map[string]string{}
	if err := readPassthrough(filepath.Join(p.credentialsDir, slug(CapNoop)), env); err != nil {
		return Resolved{}, fmt.Errorf("capability %q: %w", CapNoop, err)
	}
	return Resolved{Env: env}, nil
}

// AccessError is a declared AccessGrant row the run may not have; propose answers it with a 400.
type AccessError struct{ msg string }

func (e *AccessError) Error() string { return e.msg }

// AccessErrorf builds an AccessError for an invalid or unauthorized AccessGrant row.
func AccessErrorf(format string, a ...any) error {
	return &AccessError{msg: fmt.Sprintf(format, a...)}
}

// AccessGrantView is the provider-rendered reviewer presentation of one AccessGrant row.
type AccessGrantView struct {
	Kind        string `json:"kind"`
	Action      string `json:"action"`
	Target      string `json:"target"`
	Severity    string `json:"severity,omitempty"`
	MetricLabel string `json:"metricLabel,omitempty"`
	MetricValue string `json:"metricValue,omitempty"`
	MetricTitle string `json:"metricTitle,omitempty"`
	Footnote    string `json:"footnote,omitempty"`
}

// ProviderCapability is one capability a Provider contributes, with live availability metadata.
type ProviderCapability struct {
	Definition  Definition
	Available   bool
	Unavailable string
	APIHost     string
	Scopes      []string
}

// Resolved is the credential bundle and required runner connector keys minted for a claimed run.
type Resolved struct {
	Env           map[string]string
	ConnectorKeys []string
}

// Provider plugs write-run capabilities into *Registry without touching Decider or Authz. owner is the
// run's author: key per-person state by owner.ID; owner.Email only where the external system's username is one.
// It grows only with BaseProvider, which an implementation embeds for no-op defaults of optional methods.
type Provider interface {
	Catalog() []ProviderCapability
	ValidateFor(ctx context.Context, owner moduleapi.Person, refs []Ref) error
	// ValidateAccess validates and normalizes grants owned by this provider, refusing any not covered
	// by refs (including scopes). Implementations must be idempotent on canonicalized grants.
	ValidateAccess(
		ctx context.Context, owner moduleapi.Person, refs []Ref, grants []runspec.AccessGrant,
	) ([]runspec.AccessGrant, error)
	// Estimate enriches this provider's validated grants with best-effort advisory Meta at propose time.
	Estimate(ctx context.Context, owner moduleapi.Person, refs []Ref, grants []runspec.AccessGrant)
	// AccessSummary returns a short plain-text summary of this provider's grants.
	AccessSummary(refs []Ref, grants []runspec.AccessGrant) string
	// RenderAccess renders one owned AccessGrant into a reviewer-facing AccessGrantView.
	// Returning ok=false causes Registry to emit a high-visibility generic fallback view.
	RenderAccess(refs []Ref, grant runspec.AccessGrant) (view AccessGrantView, ok bool)
	// Resolve mints/selects per-run credentials for refs and owned grants, refusing grants not covered by refs.
	Resolve(ctx context.Context, owner moduleapi.Person, refs []Ref, grants []runspec.AccessGrant) (Resolved, error)
	Audit(log *slog.Logger)
}

// BaseProvider supplies default no-op implementations for optional Provider methods.
type BaseProvider struct{}

func (BaseProvider) ValidateFor(context.Context, moduleapi.Person, []Ref) error { return nil }

func (BaseProvider) ValidateAccess(_ context.Context, _ moduleapi.Person, _ []Ref, grants []runspec.AccessGrant) ([]runspec.AccessGrant, error) {
	if len(grants) > 0 {
		return nil, AccessErrorf("access grant kind %q has no provider validator", grants[0].Kind)
	}
	return nil, nil
}

func (BaseProvider) Estimate(context.Context, moduleapi.Person, []Ref, []runspec.AccessGrant) {}

func (BaseProvider) AccessSummary([]Ref, []runspec.AccessGrant) string { return "" }

func (BaseProvider) RenderAccess([]Ref, runspec.AccessGrant) (AccessGrantView, bool) {
	return AccessGrantView{}, false
}

func (BaseProvider) Audit(*slog.Logger) {}

// Ref is one parsed capability ask: a registry name plus the scope the proposal qualified it with.
type Ref struct {
	Name  string
	Scope string
}

func (r Ref) String() string {
	if r.Scope == "" {
		return r.Name
	}
	return r.Name + "->" + r.Scope
}

// Strings renders refs back to their stored form.
func Strings(refs []Ref) []string {
	out := make([]string, 0, len(refs))
	for _, r := range refs {
		out = append(out, r.String())
	}
	return out
}

// IsSubset reports whether every ref in narrowed appears in original.
func IsSubset(narrowed, original []Ref) bool {
	have := map[string]bool{}
	for _, r := range original {
		have[r.String()] = true
	}
	for _, r := range narrowed {
		if !have[r.String()] {
			return false
		}
	}
	return true
}

// ScopeEnvKey returns the POSEIDON_RUN_SCOPE_<CAP> environment variable name for a scoped capability.
func ScopeEnvKey(name string) string {
	return "POSEIDON_RUN_SCOPE_" + strings.ToUpper(strings.NewReplacer(":", "_", "-", "_", ".", "_").Replace(name))
}

var (
	scopePattern   = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,64}$`)
	capNamePattern = regexp.MustCompile(`^[a-z0-9][a-z0-9:._-]{0,63}$`)
	envKeyPattern  = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
)

func validateDefinition(def Definition) error {
	name := strings.TrimSpace(def.Name)
	if !capNamePattern.MatchString(name) || strings.Contains(name, "..") || strings.Contains(name, "->") {
		return fmt.Errorf("invalid capability name %q", def.Name)
	}
	for _, k := range def.EnvKeys {
		if !envKeyPattern.MatchString(k) {
			return fmt.Errorf("capability %q has invalid env key %q", name, k)
		}
	}
	for _, kind := range def.GrantKinds {
		if err := runspec.ValidateGrantKind(kind); err != nil {
			return fmt.Errorf("capability %q: %w", name, err)
		}
	}
	return nil
}

type registeredProvider struct {
	moduleID string
	core     bool
	provider Provider
	defs     []Definition
	// byDefault marks one that gives way to another module's provider of the same capability.
	byDefault bool
}

type kindOwner struct {
	provider *registeredProvider
	caps     map[string]bool
}

type registeredRetired struct {
	moduleID string
	reason   string
}

// Registry resolves capability asks against core noop and registered module providers.
type Registry struct {
	mu             sync.RWMutex
	sealed         bool
	credentialsDir string
	secrets        moduleapi.SecretsResolver
	providers      []*registeredProvider
	byCap          map[string]*registeredProvider
	bySlug         map[string]string
	byKind         map[string]*kindOwner
	providerDefs   map[string]Definition
	retired        map[string]registeredRetired
}

func resolveCredentialsDir(getenv func(string) string) string {
	if getenv == nil {
		getenv = os.Getenv
	}
	if dir := strings.TrimSpace(getenv("POSEIDON_RUN_CREDENTIALS_DIR")); dir != "" {
		return dir
	}
	return DefaultCredentialsDir
}

// NewRegistry builds the registry from the environment.
func NewRegistry(getenv func(string) string) *Registry {
	dir := resolveCredentialsDir(getenv)
	reg := &Registry{
		credentialsDir: dir,
		providers: []*registeredProvider{{
			moduleID: "core",
			core:     true,
			provider: noopProvider{credentialsDir: dir},
			defs:     []Definition{noopDefinition},
		}},
		retired: map[string]registeredRetired{},
	}
	reg.rebuildIndex()
	return reg
}

func (reg *Registry) isCoreLocked(name string) bool {
	rp := reg.byCap[name]
	return rp != nil && rp.core
}

func (reg *Registry) indexProvider(rp *registeredProvider) {
	for _, def := range rp.defs {
		reg.byCap[def.Name] = rp
		reg.bySlug[slug(def.Name)] = def.Name
		reg.providerDefs[def.Name] = def
		for _, kind := range def.GrantKinds {
			ko := reg.byKind[kind]
			if ko == nil {
				ko = &kindOwner{provider: rp, caps: map[string]bool{}}
				reg.byKind[kind] = ko
			}
			ko.caps[def.Name] = true
		}
	}
}

func (reg *Registry) rebuildIndex() {
	reg.byCap = map[string]*registeredProvider{}
	reg.bySlug = map[string]string{}
	reg.byKind = map[string]*kindOwner{}
	reg.providerDefs = map[string]Definition{}
	for _, rp := range reg.providers {
		reg.indexProvider(rp)
	}
}

// WithSecrets sets where a run's carried-over secrets come from; ignored once sealed or already wired.
func (reg *Registry) WithSecrets(s moduleapi.SecretsResolver) *Registry {
	reg.mu.Lock()
	defer reg.mu.Unlock()
	if reg.sealed || reg.secrets != nil {
		slog.Warn("writerunsapi: ignoring WithSecrets after registry was wired or sealed")
		return reg
	}
	reg.secrets = s
	return reg
}

// RunSecrets lists the secrets ownerID's runs get another value for; nil without a secrets store.
func (reg *Registry) RunSecrets(ctx context.Context, ownerID string) ([]moduleapi.RunSecret, error) {
	reg.mu.RLock()
	s := reg.secrets
	reg.mu.RUnlock()
	if s == nil {
		return nil, nil
	}
	return s.RunSecrets(ctx, ownerID)
}

// RegisterDefault is Register for a provider that gives way to another module's of the same capability, or to its retirement.
func (reg *Registry) RegisterDefault(moduleID string, p Provider) error {
	return reg.register(moduleID, p, true)
}

// displaceDefault takes capability name from another module's default provider, if one has it; the caller holds mu and
// may put reg.providers back.
func (reg *Registry) displaceDefault(moduleID, name string) {
	rp := reg.byCap[name]
	if rp == nil || !rp.byDefault || rp.moduleID == moduleID {
		return
	}
	left := *rp
	left.defs = slices.DeleteFunc(slices.Clone(rp.defs), func(d Definition) bool { return d.Name == name })
	i := slices.Index(reg.providers, rp)
	reg.providers = slices.Clone(reg.providers)
	if len(left.defs) > 0 {
		reg.providers[i] = &left
	} else {
		reg.providers = slices.Delete(reg.providers, i, i+1)
	}
	reg.rebuildIndex()
}

// Register adds a module's capability provider before Seal. Refuses core, retired, duplicate names,
// colliding slugs, invalid env keys, and GrantKinds already claimed by another provider.
func (reg *Registry) Register(moduleID string, p Provider) error {
	return reg.register(moduleID, p, false)
}

func (reg *Registry) register(moduleID string, p Provider, byDefault bool) (err error) {
	if moduleID == "" {
		return errors.New("writerunsapi: moduleID is required")
	}
	if p == nil {
		return errors.New("writerunsapi: provider is nil")
	}
	// Snapshot Catalog outside reg.mu so a provider inspecting the registry cannot deadlock.
	entries := p.Catalog()
	if len(entries) == 0 {
		return fmt.Errorf("writerunsapi: provider %q declared no capabilities", moduleID)
	}
	reg.mu.Lock()
	defer reg.mu.Unlock()
	if reg.sealed {
		return errors.New("writerunsapi: registry is sealed")
	}
	before := reg.providers
	defer func() {
		if err != nil {
			reg.providers = before
			reg.rebuildIndex()
		}
	}()
	seen := map[string]bool{}
	seenSlugs := map[string]string{}
	defs := make([]Definition, 0, len(entries))
	for _, e := range entries {
		name := strings.TrimSpace(e.Definition.Name)
		if name == "" {
			return fmt.Errorf("writerunsapi: provider %q declared an empty capability name", moduleID)
		}
		if err := validateDefinition(e.Definition); err != nil {
			return fmt.Errorf("writerunsapi: provider %q: %w", moduleID, err)
		}
		if reg.isCoreLocked(name) {
			return fmt.Errorf("writerunsapi: provider %q cannot register core capability %q", moduleID, name)
		}
		if _, isRetired := reg.retired[name]; isRetired {
			return fmt.Errorf("writerunsapi: provider %q cannot register retired capability %q", moduleID, name)
		}
		if seen[name] {
			return fmt.Errorf("writerunsapi: provider %q declared capability %q twice", moduleID, name)
		}
		reg.displaceDefault(moduleID, name)
		if _, exists := reg.byCap[name]; exists {
			return fmt.Errorf("writerunsapi: capability %q is already registered", name)
		}
		s := slug(name)
		if prev, dup := reg.bySlug[s]; dup {
			return fmt.Errorf("writerunsapi: capability %q slug %q collides with %q", name, s, prev)
		}
		if prev, dup := seenSlugs[s]; dup {
			return fmt.Errorf("writerunsapi: capability %q slug %q collides with %q", name, s, prev)
		}
		for _, kind := range e.Definition.GrantKinds {
			if existing, taken := reg.byKind[kind]; taken {
				return fmt.Errorf("writerunsapi: grant kind %q is already registered by module %q", kind, existing.provider.moduleID)
			}
		}
		seen[name] = true
		seenSlugs[s] = name
		def := e.Definition
		def.Name = name
		def.EnvKeys = slices.Clone(def.EnvKeys)
		def.GrantKinds = slices.Clone(def.GrantKinds)
		defs = append(defs, def)
	}
	rp := &registeredProvider{moduleID: moduleID, provider: p, defs: defs, byDefault: byDefault}
	reg.providers = append(reg.providers, rp)
	reg.indexProvider(rp)
	return nil
}

// RegisterRetired records a retired capability name and its replacement guidance before Seal.
func (reg *Registry) RegisterRetired(moduleID, name, reason string) error {
	name, reason = strings.TrimSpace(name), strings.TrimSpace(reason)
	if moduleID == "" {
		return errors.New("writerunsapi: moduleID is required")
	}
	if name == "" || reason == "" {
		return errors.New("writerunsapi: retired capability name and reason are required")
	}
	reg.mu.Lock()
	defer reg.mu.Unlock()
	if reg.sealed {
		return errors.New("writerunsapi: registry is sealed")
	}
	if reg.isCoreLocked(name) {
		return fmt.Errorf("writerunsapi: cannot retire core capability %q", name)
	}
	reg.displaceDefault(moduleID, name)
	if _, exists := reg.byCap[name]; exists {
		return fmt.Errorf("writerunsapi: capability %q is already registered", name)
	}
	if _, exists := reg.retired[name]; exists {
		return fmt.Errorf("writerunsapi: retired capability %q is already registered", name)
	}
	reg.retired[name] = registeredRetired{moduleID: moduleID, reason: reason}
	return nil
}

// Seal drops providers and retired entries owned by any failed module and prevents further registrations.
func (reg *Registry) Seal(failedModules ...string) {
	reg.mu.Lock()
	defer reg.mu.Unlock()
	if len(failedModules) > 0 {
		failed := map[string]bool{}
		for _, id := range failedModules {
			failed[id] = true
		}
		kept := make([]*registeredProvider, 0, len(reg.providers))
		for _, rp := range reg.providers {
			if rp.core || !failed[rp.moduleID] {
				kept = append(kept, rp)
			}
		}
		reg.providers = kept
		reg.rebuildIndex()
		for name, r := range reg.retired {
			if failed[r.moduleID] {
				delete(reg.retired, name)
			}
		}
	}
	reg.sealed = true
}

// Sealed reports whether Seal has been called.
func (reg *Registry) Sealed() bool {
	reg.mu.RLock()
	defer reg.mu.RUnlock()
	return reg.sealed
}

// Def returns the registry entry for ref. ok is false for an unknown name.
func (reg *Registry) Def(ref Ref) (Definition, bool) {
	reg.mu.RLock()
	defer reg.mu.RUnlock()
	d, ok := reg.providerDefs[ref.Name]
	return d, ok
}

// ParseCapability parses one capability string (e.g. "db:write->orders").
func (reg *Registry) ParseCapability(s string) (Ref, error) {
	raw := strings.TrimSpace(s)
	if raw == "" {
		return Ref{}, fmt.Errorf("empty capability")
	}
	name, scope := raw, ""
	for _, sep := range []string{"->", "→"} {
		if before, after, found := strings.Cut(raw, sep); found {
			name = strings.TrimSpace(before)
			scope = strings.TrimSpace(after)
			break
		}
	}
	reg.mu.RLock()
	ret, gone := reg.retired[name]
	reg.mu.RUnlock()
	if gone {
		return Ref{}, fmt.Errorf("capability %q is retired: %s", name, ret.reason)
	}
	def, ok := reg.Def(Ref{Name: name})
	if !ok {
		return Ref{}, fmt.Errorf("unknown capability %q", name)
	}
	if err := validateRefScope(Ref{Name: name, Scope: scope}, def); err != nil {
		return Ref{}, err
	}
	return Ref{Name: name, Scope: scope}, nil
}

func validateRefScope(ref Ref, def Definition) error {
	switch def.Scope {
	case ScopeRequired:
		if strings.TrimSpace(ref.Scope) == "" {
			return fmt.Errorf("capability %q requires a scope qualifier (e.g. %s->scope)", ref.Name, ref.Name)
		}
	case ScopeNone:
		if strings.TrimSpace(ref.Scope) != "" {
			return fmt.Errorf("capability %q takes no scope qualifier (got %q)", ref.Name, ref.Scope)
		}
	}
	pattern := scopePattern
	if def.ScopePattern != nil {
		pattern = def.ScopePattern
	}
	if ref.Scope != "" && !pattern.MatchString(ref.Scope) {
		return fmt.Errorf("capability %q has an invalid scope %q", ref.Name, ref.Scope)
	}
	return nil
}

// ParseCapabilities parses and de-duplicates a proposal's capability list, preserving first-seen order.
func (reg *Registry) ParseCapabilities(list []string) ([]Ref, error) {
	refs := make([]Ref, 0, len(list))
	seen := map[string]bool{}
	for _, s := range list {
		ref, err := reg.ParseCapability(s)
		if err != nil {
			return nil, err
		}
		if seen[ref.String()] {
			continue
		}
		seen[ref.String()] = true
		refs = append(refs, ref)
	}
	return refs, nil
}

func slug(name string) string {
	return strings.NewReplacer(":", "-", "/", "-", "->", "-").Replace(name)
}

// Available reports whether this deployment can grant the capability, and if not, why.
func (reg *Registry) Available(ref Ref) (bool, string) {
	reg.mu.RLock()
	rp := reg.byCap[ref.Name]
	reg.mu.RUnlock()
	if rp == nil {
		return false, fmt.Sprintf("unknown capability %q", ref.Name)
	}
	for _, c := range callCatalog(rp) {
		if strings.TrimSpace(c.Definition.Name) == ref.Name {
			return c.Available, c.Unavailable
		}
	}
	return false, fmt.Sprintf("unknown capability %q", ref.Name)
}

// AuditCredentials audits every registered provider and warns on mounted credential directories
// that no registered capability claims.
func (reg *Registry) AuditCredentials(log *slog.Logger) {
	if log == nil {
		log = slog.Default()
	}
	reg.mu.RLock()
	providers := slices.Clone(reg.providers)
	slugs := maps.Clone(reg.bySlug)
	dir := reg.credentialsDir
	reg.mu.RUnlock()
	for _, rp := range providers {
		callAudit(rp, log)
	}
	if entries, err := os.ReadDir(dir); err == nil {
		for _, e := range entries {
			if !e.IsDir() || strings.HasPrefix(e.Name(), ".") {
				continue
			}
			if _, claimed := slugs[e.Name()]; !claimed {
				log.Warn("mounted run credential directory has no registered provider",
					"slug", e.Name(), "dir", dir)
			}
		}
	}
}

func (reg *Registry) sharedEnvKeyOf(refs []Ref) error {
	owner := map[string]string{}
	for _, ref := range refs {
		def, ok := reg.Def(ref)
		if !ok {
			continue
		}
		for _, k := range def.EnvKeys {
			if other, dup := owner[k]; dup && other != def.Name {
				return fmt.Errorf("%s and %s both deliver %s; propose one run per environment", other, def.Name, k)
			}
			owner[k] = def.Name
		}
	}
	return nil
}

type providerGroup struct {
	rp   *registeredProvider
	refs []Ref
}

func (reg *Registry) groupByProvider(refs []Ref) []providerGroup {
	reg.mu.RLock()
	defer reg.mu.RUnlock()
	var groups []providerGroup
	idx := map[*registeredProvider]int{}
	for _, ref := range refs {
		rp := reg.byCap[ref.Name]
		if rp == nil {
			continue
		}
		i, ok := idx[rp]
		if !ok {
			i = len(groups)
			idx[rp] = i
			groups = append(groups, providerGroup{rp: rp})
		}
		groups[i].refs = append(groups[i].refs, ref)
	}
	return groups
}

func (reg *Registry) validateBase(refs []Ref) error {
	if err := reg.sharedEnvKeyOf(refs); err != nil {
		return err
	}
	for _, ref := range refs {
		def, ok := reg.Def(ref)
		if !ok {
			return fmt.Errorf("unknown capability %q", ref.Name)
		}
		if err := validateRefScope(ref, def); err != nil {
			return err
		}
		if ok, why := reg.Available(ref); !ok {
			return fmt.Errorf("%s", why)
		}
	}
	return nil
}

// ValidateFor runs deployment-level gates and each matching provider's ValidateFor.
func (reg *Registry) ValidateFor(ctx context.Context, owner moduleapi.Person, refs []Ref) error {
	if err := reg.validateBase(refs); err != nil {
		return err
	}
	for _, g := range reg.groupByProvider(refs) {
		if err := callValidateFor(ctx, g.rp, owner, g.refs); err != nil {
			return err
		}
	}
	return nil
}

func callValidateFor(ctx context.Context, rp *registeredProvider, owner moduleapi.Person, refs []Ref) (err error) {
	defer func() {
		if r := recover(); r != nil {
			slog.ErrorContext(ctx, "writerunsapi: provider ValidateFor panicked", "module", rp.moduleID, "panic", r)
			err = fmt.Errorf("capability provider %q failed while validating capabilities", rp.moduleID)
		}
	}()
	return rp.provider.ValidateFor(ctx, owner, refs)
}

func cloneGrant(g runspec.AccessGrant, includeMeta bool) runspec.AccessGrant {
	out := runspec.AccessGrant{
		Kind: g.Kind,
		Spec: bytes.Clone(g.Spec),
	}
	if includeMeta && len(g.Meta) > 0 {
		out.Meta = bytes.Clone(g.Meta)
	}
	return out
}

func activeCapSet(refs []Ref) map[string]bool {
	m := make(map[string]bool, len(refs))
	for _, r := range refs {
		m[r.Name] = true
	}
	return m
}

func (reg *Registry) ownerForActiveKind(kind string, activeCaps map[string]bool) (*registeredProvider, bool) {
	reg.mu.RLock()
	ko := reg.byKind[kind]
	reg.mu.RUnlock()
	if ko == nil {
		return nil, false
	}
	for capName := range ko.caps {
		if activeCaps[capName] {
			return ko.provider, true
		}
	}
	return nil, false
}

type routedGrants struct {
	grants  []runspec.AccessGrant
	indices []int
}

func (rg *routedGrants) list() []runspec.AccessGrant {
	if rg == nil {
		return nil
	}
	return rg.grants
}

func (reg *Registry) routeGrants(
	refs []Ref, grants []runspec.AccessGrant, includeMeta bool, onUnowned func(runspec.AccessGrant) error,
) (map[*registeredProvider]*routedGrants, error) {
	activeCaps := activeCapSet(refs)
	byProvider := map[*registeredProvider]*routedGrants{}
	for i, g := range grants {
		rp, ok := reg.ownerForActiveKind(g.Kind, activeCaps)
		if !ok {
			if onUnowned != nil {
				if err := onUnowned(g); err != nil {
					return nil, err
				}
			}
			continue
		}
		rg := byProvider[rp]
		if rg == nil {
			rg = &routedGrants{}
			byProvider[rp] = rg
		}
		rg.grants = append(rg.grants, cloneGrant(g, includeMeta))
		rg.indices = append(rg.indices, i)
	}
	return byProvider, nil
}

// ValidateAccess routes each grant to its owning provider in refs, enforces default-deny on
// unowned or uncovered kinds, canonicalizes Specs, strips Meta, and enforces size caps.
func (reg *Registry) ValidateAccess(
	ctx context.Context, owner moduleapi.Person, refs []Ref, grants []runspec.AccessGrant,
) ([]runspec.AccessGrant, error) {
	for _, g := range grants {
		if err := runspec.ValidateGrantKind(g.Kind); err != nil {
			return nil, AccessErrorf("%s", err.Error())
		}
	}
	routed, err := reg.routeGrants(refs, grants, false, func(g runspec.AccessGrant) error {
		return AccessErrorf("accessGrants declares kind %q, which none of this run's capabilities accept", g.Kind)
	})
	if err != nil {
		return nil, err
	}
	var out []runspec.AccessGrant
	for _, grp := range reg.groupByProvider(refs) {
		accepted, err := callValidateAccess(ctx, grp.rp, owner, grp.refs, routed[grp.rp].list())
		if err != nil {
			return nil, err
		}
		groupCaps := activeCapSet(grp.refs)
		for _, g := range accepted {
			rp, ok := reg.ownerForActiveKind(g.Kind, groupCaps)
			if !ok || rp != grp.rp {
				return nil, AccessErrorf("provider %q returned access grant kind %q not owned by its requested capabilities",
					grp.rp.moduleID, g.Kind)
			}
			canon, err := runspec.CanonicalizeGrant(g)
			if err != nil {
				return nil, AccessErrorf("%s", err.Error())
			}
			out = append(out, canon)
		}
	}
	if err := runspec.CheckAccessGrantsSize(out); err != nil {
		return nil, AccessErrorf("%s", err.Error())
	}
	return out, nil
}

// Estimate fills best-effort advisory Meta via each owning provider without allowing Spec mutations.
func (reg *Registry) Estimate(ctx context.Context, owner moduleapi.Person, refs []Ref, grants []runspec.AccessGrant) {
	if len(grants) == 0 {
		return
	}
	routed, _ := reg.routeGrants(refs, grants, true, nil)
	totalMeta := 0
	for _, g := range grants {
		totalMeta += len(g.Meta)
	}
	for _, grp := range reg.groupByProvider(refs) {
		rg := routed[grp.rp]
		if rg == nil || len(rg.indices) == 0 {
			continue
		}
		if !callEstimate(ctx, grp.rp, owner, grp.refs, rg.grants) {
			continue
		}
		for j, idx := range rg.indices {
			if len(rg.grants[j].Meta) == 0 {
				continue
			}
			canonMeta, err := runspec.CanonicalJSON(rg.grants[j].Meta)
			if err != nil {
				continue
			}
			nextTotal := totalMeta - len(grants[idx].Meta) + len(canonMeta)
			if nextTotal > runspec.MaxAccessGrantMetaBytes {
				continue
			}
			grants[idx].Meta = canonMeta
			totalMeta = nextTotal
		}
	}
}

func callEstimate(ctx context.Context, rp *registeredProvider, owner moduleapi.Person, refs []Ref, grants []runspec.AccessGrant) (ok bool) {
	defer func() {
		if r := recover(); r != nil {
			ok = false
			slog.WarnContext(ctx, "writerunsapi: provider Estimate panicked", "module", rp.moduleID, "panic", r)
		}
	}()
	rp.provider.Estimate(ctx, owner, refs, grants)
	return true
}

// AccessSummary returns a combined reviewer summary of provider-managed grants for refs.
func callValidateAccess(ctx context.Context, rp *registeredProvider, owner moduleapi.Person, refs []Ref, grants []runspec.AccessGrant) (out []runspec.AccessGrant, err error) {
	defer func() {
		if r := recover(); r != nil {
			slog.ErrorContext(ctx, "writerunsapi: provider ValidateAccess panicked", "module", rp.moduleID, "panic", r)
			out, err = nil, fmt.Errorf("capability provider %q failed while validating access grants", rp.moduleID)
		}
	}()
	return rp.provider.ValidateAccess(ctx, owner, refs, grants)
}

// AccessSummary joins every provider's one-line summary of the run's access grants.
func (reg *Registry) AccessSummary(refs []Ref, grants []runspec.AccessGrant) string {
	routed, _ := reg.routeGrants(refs, grants, true, nil)
	var parts []string
	for _, grp := range reg.groupByProvider(refs) {
		if s := strings.TrimSpace(callAccessSummary(grp.rp, grp.refs, routed[grp.rp].list())); s != "" {
			parts = append(parts, s)
		}
	}
	return strings.Join(parts, "; ")
}

func callAccessSummary(rp *registeredProvider, refs []Ref, grants []runspec.AccessGrant) (out string) {
	defer func() {
		if r := recover(); r != nil {
			slog.Warn("writerunsapi: provider AccessSummary panicked", "module", rp.moduleID, "panic", r)
			out = ""
		}
	}()
	return rp.provider.AccessSummary(refs, grants)
}

// RenderAccess renders one AccessGrantView per grant (strictly 1:1), falling back to a
// high-visibility generic view when no provider owns or renders the grant.
func (reg *Registry) RenderAccess(refs []Ref, grants []runspec.AccessGrant) []AccessGrantView {
	if len(grants) == 0 {
		return nil
	}
	refsByProvider := map[*registeredProvider][]Ref{}
	for _, grp := range reg.groupByProvider(refs) {
		refsByProvider[grp.rp] = grp.refs
	}
	views := make([]AccessGrantView, 0, len(grants))
	for _, g := range grants {
		reg.mu.RLock()
		ko := reg.byKind[g.Kind]
		reg.mu.RUnlock()
		if ko != nil {
			if v, ok := callRenderAccess(ko.provider, refsByProvider[ko.provider], cloneGrant(g, true)); ok &&
				strings.TrimSpace(v.Action) != "" && strings.TrimSpace(v.Target) != "" {
				v.Kind = g.Kind
				views = append(views, v)
				continue
			}
		}
		target := string(bytes.TrimSpace(g.Spec))
		if target == "" {
			target = "{}"
		}
		views = append(views, AccessGrantView{
			Kind:     g.Kind,
			Action:   "access",
			Target:   target,
			Severity: SeverityDestructive,
		})
	}
	return views
}

func callRenderAccess(rp *registeredProvider, refs []Ref, grant runspec.AccessGrant) (v AccessGrantView, ok bool) {
	defer func() {
		if r := recover(); r != nil {
			v, ok = AccessGrantView{}, false
			slog.Warn("writerunsapi: provider RenderAccess panicked", "module", rp.moduleID, "kind", grant.Kind, "panic", r)
		}
	}()
	return rp.provider.RenderAccess(refs, grant)
}

// Resolve builds the credential bundle and required connector keys for a claimed run as owner.
// Default-denies any grant no capability in refs owns.
func (reg *Registry) Resolve(
	ctx context.Context, owner moduleapi.Person, refs []Ref, grants []runspec.AccessGrant,
) (Resolved, error) {
	if err := reg.sharedEnvKeyOf(refs); err != nil {
		return Resolved{}, err
	}
	for _, ref := range refs {
		def, ok := reg.Def(ref)
		if !ok {
			return Resolved{}, fmt.Errorf("unknown capability %q", ref.Name)
		}
		if err := validateRefScope(ref, def); err != nil {
			return Resolved{}, err
		}
	}
	routed, err := reg.routeGrants(refs, grants, false, func(g runspec.AccessGrant) error {
		return fmt.Errorf("access grant kind %q is not owned by any granted capability", g.Kind)
	})
	if err != nil {
		return Resolved{}, err
	}
	env, err := reg.carriedEnv(ctx, owner.ID)
	if err != nil {
		return Resolved{}, err
	}
	if env == nil {
		env = map[string]string{}
	}
	var connectorKeys []string
	envOwner := map[string]string{}
	for _, grp := range reg.groupByProvider(refs) {
		res, err := callResolve(ctx, grp.rp, owner, grp.refs, routed[grp.rp].list())
		if err != nil {
			return Resolved{}, err
		}
		label := strings.Join(Strings(grp.refs), ",")
		for _, k := range slices.Sorted(maps.Keys(res.Env)) {
			if !envKeyPattern.MatchString(k) || isForbiddenProviderEnvKey(k) {
				return Resolved{}, fmt.Errorf("capability %s attempted to inject reserved env key %q", label, k)
			}
			if prev, dup := envOwner[k]; dup {
				return Resolved{}, fmt.Errorf("%s and %s both deliver %s", prev, label, k)
			}
			envOwner[k] = label
			env[k] = res.Env[k]
		}
		for _, k := range res.ConnectorKeys {
			if k != "" && !slices.Contains(connectorKeys, k) {
				connectorKeys = append(connectorKeys, k)
			}
		}
	}
	return Resolved{Env: env, ConnectorKeys: connectorKeys}, nil
}

func (reg *Registry) carriedEnv(ctx context.Context, ownerID string) (map[string]string, error) {
	reg.mu.RLock()
	s := reg.secrets
	reg.mu.RUnlock()
	if s == nil {
		return map[string]string{}, nil
	}
	env, err := s.RunEnv(ctx, ownerID)
	if err != nil {
		return nil, fmt.Errorf("reading user %s's secrets for the run failed: %w", ownerID, err)
	}
	filtered := make(map[string]string, len(env))
	for k, v := range env {
		if !envKeyPattern.MatchString(k) || isForbiddenProviderEnvKey(k) {
			slog.WarnContext(ctx, "writerunsapi: dropped reserved env key from carried secrets", "key", k)
			continue
		}
		filtered[k] = v
	}
	return filtered, nil
}

func callResolve(ctx context.Context, rp *registeredProvider, owner moduleapi.Person, refs []Ref, grants []runspec.AccessGrant) (res Resolved, err error) {
	defer func() {
		if r := recover(); r != nil {
			slog.ErrorContext(ctx, "writerunsapi: provider Resolve panicked", "module", rp.moduleID, "panic", r)
			res, err = Resolved{}, fmt.Errorf("capability provider %q panicked during credential resolution", rp.moduleID)
		}
	}()
	return rp.provider.Resolve(ctx, owner, refs, grants)
}

func callCatalog(rp *registeredProvider) (out []ProviderCapability) {
	defer func() {
		if r := recover(); r != nil {
			slog.Error("writerunsapi: provider Catalog panicked", "module", rp.moduleID, "panic", r)
			out = nil
		}
	}()
	return rp.provider.Catalog()
}

func callAudit(rp *registeredProvider, log *slog.Logger) {
	defer func() {
		if r := recover(); r != nil {
			log.Error("writerunsapi: provider Audit panicked", "module", rp.moduleID, "panic", r)
		}
	}()
	rp.provider.Audit(log)
}

func isForbiddenProviderEnvKey(name string) bool {
	upper := strings.ToUpper(strings.TrimSpace(name))
	return upper == "KUBECONFIG" || runspec.IsForbiddenRunEnvKey(upper)
}

func isForbiddenPassthroughKey(name string) bool {
	return isForbiddenProviderEnvKey(name) || strings.HasPrefix(strings.ToUpper(strings.TrimSpace(name)), "POSEIDON_")
}

func readPassthrough(dir string, env map[string]string) error {
	entries, err := os.ReadDir(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	for _, e := range entries {
		if e.IsDir() || strings.HasPrefix(e.Name(), "..") {
			continue
		}
		if !envKeyPattern.MatchString(e.Name()) || isForbiddenPassthroughKey(e.Name()) {
			return fmt.Errorf("passthrough credential %q is not an allowed env var name", e.Name())
		}
		if _, dup := env[e.Name()]; dup {
			return fmt.Errorf("passthrough credential %q collides with another capability", e.Name())
		}
		b, err := os.ReadFile(filepath.Join(dir, e.Name()))
		if err != nil {
			return err
		}
		env[e.Name()] = strings.TrimRight(string(b), "\r\n")
	}
	return nil
}

// CatalogEntry is one capability as the dashboard renders it.
type CatalogEntry struct {
	Name        string   `json:"name"`
	ScopeNeeded bool     `json:"scopeNeeded,omitempty"`
	Phase       int      `json:"phase"`
	Summary     string   `json:"summary,omitempty"`
	NeverDoes   string   `json:"neverDoes,omitempty"`
	Available   bool     `json:"available"`
	Unavailable string   `json:"unavailable,omitempty"`
	APIHost     string   `json:"apiHost,omitempty"`
	Scopes      []string `json:"scopes,omitempty"`
}

// Catalog lists core noop and every provider capability in stable rollout order with live availability.
func (reg *Registry) Catalog() []CatalogEntry {
	reg.mu.RLock()
	providers := slices.Clone(reg.providers)
	byCap := maps.Clone(reg.byCap)
	reg.mu.RUnlock()
	var out []CatalogEntry
	for _, rp := range providers {
		for _, c := range callCatalog(rp) {
			name := strings.TrimSpace(c.Definition.Name)
			if byCap[name] != rp {
				continue
			}
			out = append(out, CatalogEntry{
				Name:        c.Definition.Name,
				ScopeNeeded: c.Definition.Scope == ScopeRequired,
				Phase:       c.Definition.Phase,
				Summary:     c.Definition.Summary,
				NeverDoes:   c.Definition.NeverDoes,
				Available:   c.Available,
				Unavailable: c.Unavailable,
				APIHost:     c.APIHost,
				Scopes:      c.Scopes,
			})
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Phase != out[j].Phase {
			return out[i].Phase < out[j].Phase
		}
		return out[i].Name < out[j].Name
	})
	return out
}

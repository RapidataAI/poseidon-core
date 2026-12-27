package authz

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
)

type roleMemoKey struct{}

type roleMemo struct {
	mu    sync.Mutex
	roles map[string]Subject
}

// WithRoleMemo makes every Service read on ctx look a person's roles up once: one request asks
// the gate, then its handlers, the same question.
func WithRoleMemo(ctx context.Context) context.Context {
	if _, ok := ctx.Value(roleMemoKey{}).(*roleMemo); ok {
		return ctx
	}
	return context.WithValue(ctx, roleMemoKey{}, &roleMemo{roles: map[string]Subject{}})
}

// WithoutRoleMemo makes ctx read roles afresh again: a long-lived stream re-checks what its
// request's memo answered when it opened.
func WithoutRoleMemo(ctx context.Context) context.Context {
	return context.WithValue(ctx, roleMemoKey{}, (*roleMemo)(nil))
}

// subjectByID reads userID's Subject, remembered for ctx's request when it carries a memo.
func (s Service) subjectByID(ctx context.Context, userID string) (Subject, error) {
	m, _ := ctx.Value(roleMemoKey{}).(*roleMemo)
	if m == nil {
		return s.Subjects.SubjectByID(ctx, userID)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if sub, ok := m.roles[userID]; ok {
		return sub, nil
	}
	sub, err := s.Subjects.SubjectByID(ctx, userID)
	if err == nil {
		m.roles[userID] = sub
	}
	return sub, err
}

// Service is moduleapi.Authz over the compiled Policy: a person holds what bindings and gateway.authz.admins
// give them, and nothing else.
type Service struct {
	// Subjects reads the person a check is about; without it only a caller with no user id is checked.
	Subjects SubjectSource
	// Capabilities are the modules' own; nil knows only core's.
	Capabilities *Capabilities
	// Maintenance refuses non-admins while it is on (maintenance.Store.Check); nil never does.
	Maintenance func(ctx context.Context, userID string) error
	// AuthDisabled makes a caller with no user id an admin. Set it only when the gateway runs without sign-in.
	AuthDisabled bool
	// Bindings holds the compiled roles and bindings; nil has none. Set but not yet loaded, it refuses everything.
	Bindings *PolicyHolder
	// GroupsMaxAge is how long stored IdP groups count after their last sync; 0 keeps them.
	GroupsMaxAge time.Duration
	// Now is the clock GroupsMaxAge is judged by; nil is time.Now.
	Now func() time.Time
}

// PolicyHolder is the current Policy, swapped whole on every change to a role or binding.
type PolicyHolder struct{ p atomic.Pointer[Policy] }

// Load returns the current policy, nil before the first Store.
func (h *PolicyHolder) Load() *Policy {
	if h == nil {
		return nil
	}
	return h.p.Load()
}

// Store makes p the policy every later check reads.
func (h *PolicyHolder) Store(p *Policy) { h.p.Store(p) }

// errPolicyNotLoaded is a check made before the roles and bindings were first read.
var errPolicyNotLoaded = errors.New("authz: roles and bindings are not loaded yet")

// resolved is a person's roles: built-in ones (from gateway.authz.admins or a binding) and the custom roles
// bindings give them.
type resolved struct {
	ranked moduleapi.Roles
	custom []string
	policy *Policy
}

var _ moduleapi.Authz = Service{}

// HighestRole returns the caller's highest built-in role, viewer when they hold only custom roles,
// or NoRole when they hold none. Fails closed on lookup error.
func (s Service) HighestRole(ctx context.Context, userID string) (moduleapi.Role, error) {
	r, err := s.rolesOf(ctx, userID)
	if err != nil {
		return NoRole, err
	}
	return r.highest(), nil
}

func (r resolved) highest() moduleapi.Role {
	if h := r.ranked.Highest(); h.Valid() {
		return h
	}
	if len(r.custom) > 0 {
		return moduleapi.RoleViewer
	}
	return NoRole
}

// AccessOf reports whether a signed-in person, read as sub, holds any role, as HasAccess would.
func (s Service) AccessOf(sub Subject) bool {
	r, err := s.resolveSubject(sub)
	return err == nil && r.highest().Valid()
}

// CanSubject is Can for a person already read as sub, for a caller that read them with other facts.
func (s Service) CanSubject(ctx context.Context, sub Subject, p moduleapi.Permission) bool {
	r, err := s.resolveSubject(sub)
	if err != nil {
		slog.WarnContext(ctx, "authz: roles unavailable; denying", "permission", p, "err", err)
		return false
	}
	return s.decide(ctx, r, p, "")
}

// HasAccess reports whether userID holds any role, built in or custom.
func (s Service) HasAccess(ctx context.Context, userID string) bool {
	r, err := s.HighestRole(ctx, userID)
	if err != nil {
		slog.WarnContext(ctx, "authz: role lookup failed; denying access", "user", userID, "err", err)
		return false
	}
	return r.Valid()
}

// Can implements moduleapi.Authz.
func (s Service) Can(ctx context.Context, userID string, p moduleapi.Permission) bool {
	return s.CanOn(ctx, userID, p, "")
}

// CanOn implements moduleapi.Authz. A built-in member or viewer holds a scoped permission on every resource
// but those gateway.authz.restricted names for it; with resource "" any rule granting p passes.
func (s Service) CanOn(ctx context.Context, userID string, p moduleapi.Permission, resource string) bool {
	r, err := s.rolesOf(ctx, userID)
	if err != nil {
		slog.WarnContext(ctx, "authz: role lookup failed; denying", "permission", p, "user", userID, "err", err)
		return false
	}
	return s.decide(ctx, r, p, resource)
}

func (s Service) decide(ctx context.Context, r resolved, p moduleapi.Permission, resource string) bool {
	allow, ok := s.rule(p)
	if !ok {
		slog.WarnContext(ctx, "authz: unknown permission; denying", "permission", p)
		return false
	}
	if r.ranked.Has(moduleapi.RoleAdmin) {
		return true
	}
	if len(r.ranked) > 0 && safeAllow(ctx, p, allow, r.ranked) && !r.policy.restrictedOn(p, resource) {
		return true
	}
	return r.policy.Allows(r.custom, p, resource)
}

// Resources implements moduleapi.Authz. A built-in role holding p with restricted resources holds every
// resource but those, which no list says: all is false then, and CanOn answers for one resource.
func (s Service) Resources(ctx context.Context, userID string, p moduleapi.Permission) ([]string, bool) {
	allow, ok := s.rule(p)
	if !ok {
		return nil, false
	}
	r, err := s.rolesOf(ctx, userID)
	if err != nil {
		slog.WarnContext(ctx, "authz: role lookup failed; denying", "permission", p, "user", userID, "err", err)
		return nil, false
	}
	if r.ranked.Has(moduleapi.RoleAdmin) {
		return nil, true
	}
	if len(r.ranked) > 0 && safeAllow(ctx, p, allow, r.ranked) && !r.policy.anyRestricted(p) {
		return nil, true
	}
	return r.policy.resources(r.custom, p)
}

func safeAllow(ctx context.Context, c moduleapi.Capability, allow func(moduleapi.Roles) bool, roles moduleapi.Roles) (ok bool) {
	defer func() {
		if r := recover(); r != nil {
			slog.ErrorContext(ctx, "authz: capability rule panicked; denying", "capability", c, "panic", r)
			ok = false
		}
	}()
	return allow(roles)
}

// rolesOf resolves userID's roles. Without a user id that is admin when auth is disabled, else none; a failed
// lookup is an error, never a guess, and so is a policy not loaded yet.
func (s Service) rolesOf(ctx context.Context, userID string) (resolved, error) {
	userID = strings.TrimSpace(userID)
	if userID == "" {
		r, err := s.resolveSubject(Subject{})
		if err == nil && s.AuthDisabled {
			r.ranked = moduleapi.Roles{moduleapi.RoleAdmin}
		}
		return r, err
	}
	if s.Subjects == nil {
		return resolved{}, fmt.Errorf("authz: no subject source configured")
	}
	sub, err := s.subjectByID(ctx, userID)
	if err != nil {
		return resolved{}, err
	}
	return s.resolveSubject(sub)
}

// resolveSubject is sub's built-in roles (gateway.authz.admins and bindings) and custom roles.
func (s Service) resolveSubject(sub Subject) (resolved, error) {
	policy := s.Bindings.Load()
	if s.Bindings != nil && policy == nil {
		return resolved{}, errPolicyNotLoaded
	}
	r := resolved{policy: policy}
	if policy.HelmAdmin(sub.Email) {
		r.ranked = moduleapi.Roles{moduleapi.RoleAdmin}
	}
	for _, name := range policy.RolesOf(sub.Email, s.freshGroups(sub)) {
		if role := moduleapi.Role(name); role.Valid() {
			if !r.ranked.Has(role) {
				r.ranked = append(r.ranked, role)
			}
		} else {
			r.custom = append(r.custom, name)
		}
	}
	return r, nil
}

// RoleGrant is one role a person holds and what gives it to them: Source as a code, Via in words.
type RoleGrant struct {
	Role   string `json:"role"`
	Source string `json:"source"`
	Via    string `json:"via"`
}

// The sources of a RoleGrant.
const (
	FromHelm    = "helm"
	FromBinding = "binding"
)

// Explain lists sub's roles with where each comes from: gateway.authz.admins or a binding.
func (s Service) Explain(sub Subject) ([]RoleGrant, error) {
	policy := s.Bindings.Load()
	if s.Bindings != nil && policy == nil {
		return nil, errPolicyNotLoaded
	}
	out := []RoleGrant{}
	if policy.HelmAdmin(sub.Email) {
		out = append(out, RoleGrant{Role: RoleAdmin, Source: FromHelm, Via: "set in Helm"})
	}
	why := policy.Why(sub.Email, s.freshGroups(sub))
	for _, role := range policy.RolesOf(sub.Email, s.freshGroups(sub)) {
		for _, via := range why[role] {
			out = append(out, RoleGrant{Role: role, Source: FromBinding, Via: via})
		}
	}
	return out, nil
}

// freshGroups is sub's stored groups while their last sync is within GroupsMaxAge, else none.
func (s Service) freshGroups(sub Subject) []string {
	if !s.SyncedRecently(sub) {
		return nil
	}
	return sub.Groups
}

// SyncedRecently reports whether sub's groups were read from the identity provider within GroupsMaxAge.
func (s Service) SyncedRecently(sub Subject) bool {
	if sub.GroupsAt.IsZero() {
		return false
	}
	now := time.Now
	if s.Now != nil {
		now = s.Now
	}
	return s.GroupsMaxAge <= 0 || now().Sub(sub.GroupsAt) <= s.GroupsMaxAge
}

func (s Service) rule(c moduleapi.Capability) (func(moduleapi.Roles) bool, bool) {
	if min, ok := coreCapabilities[c]; ok {
		return func(r moduleapi.Roles) bool { return r.AtLeast(min) }, true
	}
	return s.Capabilities.lookup(c)
}

// Paused implements moduleapi.Authz.
func (s Service) Paused(ctx context.Context, userID string) error {
	if s.Maintenance == nil {
		return nil
	}
	return s.Maintenance(ctx, userID)
}

// Register adds a module's own capabilities to the policy's registry; without one it refuses.
func (s Service) Register(module string, rules []moduleapi.CapabilityRule) error {
	if s.Capabilities == nil {
		return fmt.Errorf("authz: no capability registry for module %s", module)
	}
	return s.Capabilities.Register(module, rules)
}

// Withdraw removes every capability module registered; no-op without a registry.
func (s Service) Withdraw(module string) {
	s.Capabilities.Withdraw(module)
}

// Seal freezes the policy's capability registry against further Register or Withdraw calls.
func (s Service) Seal() {
	s.Capabilities.Seal()
}

type capRule struct {
	module string
	allow  func(moduleapi.Roles) bool
}

// Capabilities holds the rules enabled modules declare (Manifest.Capabilities). The module
// host registers them before any module provisions; Can reads them afterwards.
type Capabilities struct {
	mu     sync.RWMutex
	sealed bool
	rules  map[moduleapi.Capability]capRule
}

// Seal prevents any further capability registration or withdrawal.
func (cs *Capabilities) Seal() {
	if cs == nil {
		return
	}
	cs.mu.Lock()
	cs.sealed = true
	cs.mu.Unlock()
}

// Register adds module's rules (Manifest.Validate checked their names), refusing one core or
// another module already defines.
func (cs *Capabilities) Register(module string, rules []moduleapi.CapabilityRule) error {
	if strings.TrimSpace(module) == "" {
		return fmt.Errorf("authz: capability registration requires a non-empty module id")
	}
	add := map[moduleapi.Capability]capRule{}
	cs.mu.Lock()
	defer cs.mu.Unlock()
	if cs.sealed {
		return fmt.Errorf("authz: capability registry is sealed")
	}
	for _, r := range rules {
		if strings.TrimSpace(string(r.Capability)) == "" {
			return fmt.Errorf("authz: module %s declared an empty capability", module)
		}
		_, core := coreCapabilities[r.Capability]
		_, taken := cs.rules[r.Capability]
		_, twice := add[r.Capability]
		if core || taken || twice {
			return fmt.Errorf("authz: module %s may not declare capability %q", module, r.Capability)
		}
		if allow := r.Allow; allow != nil {
			add[r.Capability] = capRule{module: module, allow: allow}
		} else if min := r.MinRole; min.Valid() {
			add[r.Capability] = capRule{module: module, allow: func(roles moduleapi.Roles) bool { return roles.AtLeast(min) }}
		} else {
			return fmt.Errorf("authz: capability %s has neither a MinRole nor an Allow", r.Capability)
		}
	}
	if cs.rules == nil {
		cs.rules = add
	} else {
		maps.Copy(cs.rules, add)
	}
	return nil
}

// Withdraw drops every capability registered by module; allowed after Seal so mount failures still revoke permissions.
func (cs *Capabilities) Withdraw(module string) {
	if cs == nil {
		return
	}
	cs.mu.Lock()
	defer cs.mu.Unlock()
	for c, r := range cs.rules {
		if r.module == module {
			delete(cs.rules, c)
		}
	}
}

func (cs *Capabilities) lookup(c moduleapi.Capability) (func(moduleapi.Roles) bool, bool) {
	if cs == nil {
		return nil, false
	}
	cs.mu.RLock()
	defer cs.mu.RUnlock()
	r, ok := cs.rules[c]
	return r.allow, ok
}

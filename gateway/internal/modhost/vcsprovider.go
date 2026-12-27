package modhost

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
	"github.com/RapidataAI/poseidon-core/pkg/obs"
)

// VCSProviderCore is core's side of moduleapi.VCSProvider: everything except host-managed registrations.
type VCSProviderCore interface {
	Summon(ctx context.Context, provider, prompt, ownerID string) (string, error)
	LinkSpawned(ctx context.Context, provider, vessel, repo string, number int, url string) error
	TrackedPRs(ctx context.Context, q moduleapi.TrackedPRQuery) ([]moduleapi.TrackedPR, error)
	Alert(ctx context.Context, a moduleapi.PRAlert) error
	HearsCheckSuites() bool
	HearsPipelines() bool
	AllowedNamespaces() []string
	PrimaryNamespace() string
	PublishWorkloadSecret(ctx context.Context, name string, owner *metav1.OwnerReference, data map[string][]byte) error
	DeleteWorkloadSecret(ctx context.Context, name string) error
}

type prResolver struct {
	m  *module
	fn moduleapi.PRResolver
}

type prOpenerReg struct {
	m      *module
	opener moduleapi.PROpener
}

type hintsReg struct {
	m  *module
	fn moduleapi.PRHintsFunc
}

type workloadTokenReg struct {
	m    *module
	host string
	src  moduleapi.WorkloadTokenSource
}

type prViewerRolesReg struct {
	m  *module
	fn moduleapi.PRViewerRoles
}

func normalizeWorkloadHost(info moduleapi.VCSProviderInfo) string {
	h := strings.ToLower(strings.TrimSpace(info.Host))
	h = strings.TrimPrefix(h, "https://")
	h = strings.TrimPrefix(h, "http://")
	h = strings.TrimRight(h, "/")
	if h == "" && strings.EqualFold(strings.TrimSpace(info.ID), "github") {
		return "github.com"
	}
	return h
}

func workloadSourceKey(info moduleapi.VCSProviderInfo) string {
	if h := normalizeWorkloadHost(info); h != "" {
		return h
	}
	if id := strings.ToLower(strings.TrimSpace(info.ID)); id != "" {
		return "id:" + id
	}
	return ""
}

func (mh *moduleHost) VCSProvider() moduleapi.VCSProvider {
	mh.useSeam(moduleapi.SeamVCSProvider)
	var core VCSProviderCore = noProvider{}
	if c := mh.h.svc.VCSProvider; c != nil {
		core = c
	}
	return moduleProvider{VCSProviderCore: core, mh: mh}
}

type moduleProvider struct {
	VCSProviderCore
	mh *moduleHost
}

func (p moduleProvider) PublishWorkloadSecret(ctx context.Context, name string, owner *metav1.OwnerReference, data map[string][]byte) error {
	if !p.mh.m.man.VCSProvider {
		return fmt.Errorf("modhost: module %s is not a VCS provider", p.mh.m.man.ID)
	}
	return p.VCSProviderCore.PublishWorkloadSecret(ctx, name, owner, data)
}

func (p moduleProvider) DeleteWorkloadSecret(ctx context.Context, name string) error {
	if !p.mh.m.man.VCSProvider {
		return fmt.Errorf("modhost: module %s is not a VCS provider", p.mh.m.man.ID)
	}
	return p.VCSProviderCore.DeleteWorkloadSecret(ctx, name)
}

func (p moduleProvider) Hints(ref moduleapi.PRRef) moduleapi.PRHints {
	return p.mh.h.Hints(ref)
}

func (p moduleProvider) ResolvePRs(fn moduleapi.PRResolver) {
	m := p.mh.m
	if m.sealed || fn == nil {
		panic("modhost: module " + m.man.ID + " registered a PR resolver outside Provision or a nil one")
	}
	if m.resolver != nil {
		panic("modhost: module " + m.man.ID + " registered two PR resolvers")
	}
	m.resolver = fn
}

func (p moduleProvider) OpenPRs(opener moduleapi.PROpener) {
	m := p.mh.m
	if m.sealed || opener == nil {
		panic("modhost: module " + m.man.ID + " registered a PR opener outside Provision or a nil one")
	}
	if !m.man.VCSProvider {
		panic("modhost: module " + m.man.ID + " is not a VCS provider")
	}
	if m.prOpener != nil {
		panic("modhost: module " + m.man.ID + " registered two PR openers")
	}
	m.prOpener = opener
}

func (p moduleProvider) RegisterHints(fn moduleapi.PRHintsFunc) {
	m := p.mh.m
	if m.sealed || fn == nil {
		panic("modhost: module " + m.man.ID + " registered PR hints outside Provision or nil")
	}
	m.hints = append(m.hints, fn)
}

func (p moduleProvider) RegisterWorkloadTokens(src moduleapi.WorkloadTokenSource) {
	m := p.mh.m
	if m.sealed || src == nil {
		panic("modhost: module " + m.man.ID + " registered a workload token source outside Provision or nil")
	}
	if !m.man.VCSProvider {
		panic("modhost: module " + m.man.ID + " is not a VCS provider")
	}
	if key := workloadSourceKey(src.Info()); key != "" {
		for _, prev := range m.workloadTokens {
			if workloadSourceKey(prev.Info()) == key {
				panic("modhost: module " + m.man.ID + " registered two workload token sources for " + key)
			}
		}
	}
	m.workloadTokens = append(m.workloadTokens, src)
}

func (p moduleProvider) PRViewerRoles(fn moduleapi.PRViewerRoles) {
	m := p.mh.m
	if m.sealed || fn == nil {
		panic("modhost: module " + m.man.ID + " registered PR viewer roles outside Provision or a nil one")
	}
	if m.viewerRoles != nil {
		panic("modhost: module " + m.man.ID + " registered two PR viewer-roles hooks")
	}
	m.viewerRoles = fn
}
func (h *Host) commitResolver(m *module) error {
	if m.resolver == nil {
		return nil
	}
	if held := h.resolver.Load(); held != nil && held.m != m {
		return fmt.Errorf("module %s already resolves pull requests", held.m.man.ID)
	}
	h.resolver.Store(&prResolver{m: m, fn: m.resolver})
	return nil
}

func (h *Host) commitPROpener(m *module) error {
	if m.prOpener == nil {
		return nil
	}
	if held := h.prOpener.Load(); held != nil && held.m != m {
		return fmt.Errorf("module %s already opens pull requests", held.m.man.ID)
	}
	h.prOpener.Store(&prOpenerReg{m: m, opener: m.prOpener})
	return nil
}

func (h *Host) commitHints(m *module) {
	if len(m.hints) == 0 {
		return
	}
	h.vcsMu.Lock()
	for _, fn := range m.hints {
		h.hints = append(h.hints, hintsReg{m: m, fn: fn})
	}
	h.vcsMu.Unlock()
	m.hints = nil
}

func (h *Host) commitWorkloadTokens(m *module) error {
	if len(m.workloadTokens) == 0 {
		return nil
	}
	h.vcsMu.Lock()
	defer h.vcsMu.Unlock()
	claimed := make(map[string]string, len(h.workloadTokens)+len(m.workloadTokens))
	for _, reg := range h.workloadTokens {
		if !reg.m.vcsDown.Load() && reg.host != "" {
			claimed[reg.host] = reg.m.man.ID
		}
	}
	pending := make([]workloadTokenReg, 0, len(m.workloadTokens))
	for _, src := range m.workloadTokens {
		key := workloadSourceKey(src.Info())
		if key != "" {
			if prev, dup := claimed[key]; dup {
				return fmt.Errorf("module %s already provides workload tokens for %q", prev, key)
			}
			claimed[key] = m.man.ID
		}
		pending = append(pending, workloadTokenReg{m: m, host: key, src: src})
	}
	h.workloadTokens = append(h.workloadTokens, pending...)
	m.workloadTokens = nil
	return nil
}

func (h *Host) commitViewerRoles(m *module) error {
	if m.viewerRoles == nil {
		return nil
	}
	if held := h.viewerRoles.Load(); held != nil && held.m != m {
		return fmt.Errorf("module %s already reports PR viewer roles", held.m.man.ID)
	}
	h.viewerRoles.Store(&prViewerRolesReg{m: m, fn: m.viewerRoles})
	return nil
}

func (h *Host) withdrawResolver(m *module) {
	if held := h.resolver.Load(); held != nil && held.m == m {
		h.resolver.Store(nil)
	}
}

// failPROpener retains a failed claimant so Host.PROpener fails closed instead of falling back.
func (h *Host) failPROpener(m *module) {
	if (m.prOpener != nil || m.man.VCSProvider) && h.prOpener.Load() == nil {
		h.prOpener.Store(&prOpenerReg{m: m})
	}
}

// Hints merges non-empty PRHints from all active modules in registration order, ignoring down modules.
func (h *Host) Hints(ref moduleapi.PRRef) moduleapi.PRHints {
	h.vcsMu.RLock()
	regs := append([]hintsReg(nil), h.hints...)
	h.vcsMu.RUnlock()
	var merged moduleapi.PRHints
	for _, reg := range regs {
		if reg.m.vcsDown.Load() {
			continue
		}
		got := h.callHints(reg, ref)
		if got.ProviderName != "" {
			merged.ProviderName = got.ProviderName
		}
		if got.ReadThreads != "" {
			merged.ReadThreads = got.ReadThreads
		}
		if got.Reply != "" {
			merged.Reply = got.Reply
		}
		if got.RequestReview != "" {
			merged.RequestReview = got.RequestReview
		}
		if got.Checks != "" {
			merged.Checks = got.Checks
		}
	}
	return merged
}

func (h *Host) callHints(reg hintsReg, ref moduleapi.PRRef) (out moduleapi.PRHints) {
	defer func() {
		if r := recover(); r != nil {
			out = moduleapi.PRHints{}
			h.cfg.Log.Error("modules: a PR hints provider panicked", "module", reg.m.man.ID, "panic", r)
		}
	}()
	return reg.fn(ref)
}

// WorkloadTokens returns active modules' WorkloadTokenSources in registration order.
func (h *Host) WorkloadTokens() []moduleapi.WorkloadTokenSource {
	h.vcsMu.RLock()
	defer h.vcsMu.RUnlock()
	var out []moduleapi.WorkloadTokenSource
	for _, reg := range h.workloadTokens {
		if !reg.m.vcsDown.Load() {
			out = append(out, reg.src)
		}
	}
	return out
}

// PROpener returns a PROpener delegating to the module registered via OpenPRs, failing closed if a
// VCSProvider claimant failed; with no claimant it answers ErrNoPROpener.
func (h *Host) PROpener() moduleapi.PROpener { return hostPROpener{h: h} }

type hostPROpener struct{ h *Host }

func (p hostPROpener) active() (moduleapi.PROpener, error) {
	if held := p.h.prOpener.Load(); held != nil {
		if held.m.vcsDown.Load() || held.opener == nil {
			return nil, fmt.Errorf("PR opener module %s is unavailable", held.m.man.ID)
		}
		return held.opener, nil
	}
	return nil, nil
}

func (p hostPROpener) Provider() moduleapi.VCSProviderInfo {
	if op, err := p.active(); err == nil && op != nil {
		return op.Provider()
	}
	if held := p.h.prOpener.Load(); held != nil {
		return moduleapi.VCSProviderInfo{ID: held.m.man.ID, DisplayName: held.m.man.Title}
	}
	return moduleapi.VCSProviderInfo{}
}

func (p hostPROpener) Credential(ctx context.Context, email string) (moduleapi.PRCredential, bool, error) {
	op, err := p.active()
	if err != nil {
		return moduleapi.PRCredential{}, false, err
	}
	if op == nil {
		return moduleapi.PRCredential{}, false, moduleapi.ErrNoPROpener
	}
	return op.Credential(ctx, email)
}

func (p hostPROpener) OpenPullRequest(ctx context.Context, cred moduleapi.PRCredential, repo string,
	pr moduleapi.NewPullRequest) (moduleapi.CreatedPullRequest, error) {
	op, err := p.active()
	if err != nil {
		return moduleapi.CreatedPullRequest{}, err
	}
	if op == nil {
		return moduleapi.CreatedPullRequest{}, moduleapi.ErrNoPROpener
	}
	return op.OpenPullRequest(ctx, cred, repo, pr)
}

// RepoPublic asks the active opener; one without moduleapi.PRRepoVisibility answers an error.
func (p hostPROpener) RepoPublic(ctx context.Context, cred moduleapi.PRCredential, repo string) (bool, error) {
	op, err := p.active()
	if err != nil {
		return false, err
	}
	vis, ok := op.(moduleapi.PRRepoVisibility)
	if !ok {
		return false, errors.New("the PR opener cannot tell a repository's visibility")
	}
	return vis.RepoPublic(ctx, cred, repo)
}

func (h *Host) withdrawViewerRoles(m *module) {
	if held := h.viewerRoles.Load(); held != nil && held.m == m {
		h.viewerRoles.Store(nil)
	}
}

// ResolvePRs asks the module that registered a resolver to place refs; places none when down or panicking.
func (h *Host) ResolvePRs(ctx context.Context, refs []moduleapi.PRRef) (placed map[moduleapi.PRRef]moduleapi.PRStatus) {
	held := h.resolver.Load()
	if held == nil || held.m.vcsDown.Load() {
		return nil
	}
	start, outcome := time.Now(), obs.HookOK
	defer func() {
		if r := recover(); r != nil {
			placed, outcome = nil, obs.HookError
			h.cfg.Log.ErrorContext(ctx, "modules: a PR resolver panicked", "module", held.m.man.ID, "panic", r)
		}
		h.cfg.Metrics.RecordModuleHook(ctx, held.m.man.ID, "inbox", outcome, time.Since(start))
	}()
	return held.fn(ctx, refs)
}

// PRViewerRoles asks the registered module how email relates to each PR in refs; it returns
// nil when none is on, or it errored or panicked.
func (h *Host) PRViewerRoles(ctx context.Context, userID string, refs []moduleapi.PRRef) (roles map[moduleapi.PRRef]moduleapi.PRViewerRole) {
	held := h.viewerRoles.Load()
	if held == nil || held.m.vcsDown.Load() {
		return nil
	}
	start, outcome := time.Now(), obs.HookOK
	defer func() {
		if r := recover(); r != nil {
			roles, outcome = nil, obs.HookError
			h.cfg.Log.ErrorContext(ctx, "modules: PR viewer roles hook panicked", "module", held.m.man.ID, "panic", r)
		}
		h.cfg.Metrics.RecordModuleHook(ctx, held.m.man.ID, "chat_state", outcome, time.Since(start))
	}()
	got, err := held.fn(ctx, userID, refs)
	if err != nil {
		outcome = obs.HookError
		h.cfg.Log.WarnContext(ctx, "modules: PR viewer roles hook failed", "module", held.m.man.ID, "error", err)
		return nil
	}
	return got
}

var errNoProvider = errors.New("modhost: no VCS provider services configured")

type noProvider struct{}

func (noProvider) Summon(context.Context, string, string, string) (string, error) {
	return "", errNoProvider
}
func (noProvider) LinkSpawned(context.Context, string, string, string, int, string) error {
	return errNoProvider
}
func (noProvider) TrackedPRs(context.Context, moduleapi.TrackedPRQuery) ([]moduleapi.TrackedPR, error) {
	return nil, errNoProvider
}
func (noProvider) Alert(context.Context, moduleapi.PRAlert) error { return errNoProvider }
func (noProvider) HearsCheckSuites() bool                         { return false }
func (noProvider) HearsPipelines() bool                           { return false }
func (noProvider) AllowedNamespaces() []string                    { return nil }
func (noProvider) PrimaryNamespace() string                       { return "" }
func (noProvider) PublishWorkloadSecret(context.Context, string, *metav1.OwnerReference, map[string][]byte) error {
	return errNoProvider
}
func (noProvider) DeleteWorkloadSecret(context.Context, string) error { return errNoProvider }

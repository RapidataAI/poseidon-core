package moduletest

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
)

// Summoned is one vessel a module summoned through VCSProvider.
type Summoned struct {
	Provider, Vessel, Prompt, OwnerID string
}

// LinkedPR is one LinkSpawned call.
type LinkedPR struct {
	Provider, Vessel, Repo string
	Number                 int
	URL                    string
}

// WorkloadSecretRecord is one published workload-token Secret in the moduletest fake.
type WorkloadSecretRecord struct {
	Owner *metav1.OwnerReference
	Data  map[string][]byte
}

// VCSProvider is a fake moduleapi.VCSProvider: it records calls, names vessels session-1, … and
// answers TrackedPRs from Tracked as core does; the host's bus says whether it hears suites.
type VCSProvider struct {
	Tracked    []moduleapi.TrackedPR
	Org        string
	Namespaces []string
	// SummonErr, LinkErr, AlertErr, PublishSecretErr and DeleteSecretErr fail those calls after recording them.
	SummonErr, LinkErr, AlertErr, PublishSecretErr, DeleteSecretErr error

	mu              sync.Mutex
	summoned        []Summoned
	links           []LinkedPR
	alerts          []moduleapi.PRAlert
	resolver        moduleapi.PRResolver
	opener          moduleapi.PROpener
	viewerRoles     moduleapi.PRViewerRoles
	hints           []moduleapi.PRHintsFunc
	workloadTokens  []moduleapi.WorkloadTokenSource
	workloadSecrets map[string]WorkloadSecretRecord
	deletedSecrets  []string
	hears           func() bool
	hearsPipelines  func() bool
}

// WithVCSProvider replaces the default *VCSProvider fake.
func WithVCSProvider(p *VCSProvider) Option { return func(h *Host) { h.provider = p } }

// VCSProvider implements moduleapi.Host.
func (h *Host) VCSProvider() moduleapi.VCSProvider {
	h.useSeam(moduleapi.SeamVCSProvider)
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.provider == nil {
		h.provider = &VCSProvider{}
	}
	p := h.provider
	p.mu.Lock()
	p.hears = func() bool { return h.VCSBus().HearsCheckSuites() }
	p.hearsPipelines = func() bool { return h.VCSBus().HearsPipelines() }
	p.mu.Unlock()
	return providerOf{p, h}
}

// Provider is the *VCSProvider behind VCSProvider, for a test to read what the module did.
func (h *Host) Provider() *VCSProvider {
	h.VCSProvider()
	return h.provider
}

// PRResolver is what the module registered with ResolvePRs, nil when nothing.
func (h *Host) PRResolver() moduleapi.PRResolver {
	p := h.Provider()
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.resolver
}

// PROpener is what the module registered with OpenPRs, nil when nothing.
func (h *Host) PROpener() moduleapi.PROpener {
	p := h.Provider()
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.opener
}

// WorkloadTokens returns the workload token sources registered via RegisterWorkloadTokens.
func (h *Host) WorkloadTokens() []moduleapi.WorkloadTokenSource {
	p := h.Provider()
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]moduleapi.WorkloadTokenSource(nil), p.workloadTokens...)
}

// PRViewerRoles is what the module registered with PRViewerRoles, nil when nothing.
func (h *Host) PRViewerRoles() moduleapi.PRViewerRoles {
	p := h.Provider()
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.viewerRoles
}

// providerOf refuses registrations outside Provision, as the gateway does.
type providerOf struct {
	*VCSProvider
	h *Host
}

func (p providerOf) ResolvePRs(fn moduleapi.PRResolver) {
	p.h.mu.Lock()
	sealed := p.h.sealed
	p.h.mu.Unlock()
	p.mu.Lock()
	defer p.mu.Unlock()
	if sealed || fn == nil || p.resolver != nil {
		panic("moduletest: a PR resolver registered outside Provision, nil or twice; the gateway refuses it")
	}
	p.resolver = fn
}

func (p providerOf) OpenPRs(opener moduleapi.PROpener) {
	p.h.mu.Lock()
	sealed := p.h.sealed
	p.h.mu.Unlock()
	p.mu.Lock()
	defer p.mu.Unlock()
	if sealed || opener == nil || p.opener != nil {
		panic("moduletest: a PR opener registered outside Provision, nil or twice; the gateway refuses it")
	}
	p.opener = opener
}

func (p providerOf) RegisterHints(fn moduleapi.PRHintsFunc) {
	p.h.mu.Lock()
	sealed := p.h.sealed
	p.h.mu.Unlock()
	p.mu.Lock()
	defer p.mu.Unlock()
	if sealed || fn == nil {
		panic("moduletest: PR hints registered outside Provision or nil")
	}
	p.hints = append(p.hints, fn)
}

func (p providerOf) RegisterWorkloadTokens(src moduleapi.WorkloadTokenSource) {
	p.h.mu.Lock()
	sealed := p.h.sealed
	p.h.mu.Unlock()
	p.mu.Lock()
	defer p.mu.Unlock()
	if sealed || src == nil {
		panic("moduletest: workload token source registered outside Provision or nil")
	}
	p.workloadTokens = append(p.workloadTokens, src)
}

func (p providerOf) PRViewerRoles(fn moduleapi.PRViewerRoles) {
	p.h.mu.Lock()
	sealed := p.h.sealed
	p.h.mu.Unlock()
	p.mu.Lock()
	defer p.mu.Unlock()
	if sealed || fn == nil || p.viewerRoles != nil {
		panic("moduletest: PR viewer roles registered outside Provision, nil or twice; the gateway refuses it")
	}
	p.viewerRoles = fn
}

func (p *VCSProvider) Summon(_ context.Context, provider, prompt, ownerID string) (string, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	name := fmt.Sprintf("session-%d", len(p.summoned)+1)
	p.summoned = append(p.summoned, Summoned{Provider: provider, Vessel: name, Prompt: prompt, OwnerID: ownerID})
	if p.SummonErr != nil {
		return "", p.SummonErr
	}
	return name, nil
}

func (p *VCSProvider) LinkSpawned(_ context.Context, provider, vessel, repo string, number int, url string) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.links = append(p.links, LinkedPR{Provider: provider, Vessel: vessel, Repo: repo, Number: number, URL: url})
	return p.LinkErr
}

func (p *VCSProvider) TrackedPRs(_ context.Context, q moduleapi.TrackedPRQuery) ([]moduleapi.TrackedPR, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	picked := map[string]bool{}
	for _, pr := range p.Tracked {
		if q.Provider != "" && pr.Provider != "" && !strings.EqualFold(pr.Provider, q.Provider) {
			continue
		}
		outside := pr.Repo != "" && (q.Unmerged || q.OutsideOrg != "" &&
			!strings.HasPrefix(strings.ToLower(pr.Repo), strings.ToLower(strings.Trim(q.OutsideOrg, "/"))+"/"))
		switch {
		case q.Repo != "" && pr.Repo == q.Repo, q.Vessel != "" && pr.Vessel == q.Vessel:
			picked[pr.Vessel] = true
		case outside && pr.State != moduleapi.PRStateMerged:
			picked[pr.Vessel] = true
		}
	}
	var out []moduleapi.TrackedPR
	for _, pr := range p.Tracked {
		if picked[pr.Vessel] {
			out = append(out, pr)
		}
	}
	return out, nil
}

func (p *VCSProvider) Alert(_ context.Context, a moduleapi.PRAlert) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.alerts = append(p.alerts, a)
	return p.AlertErr
}

func (p *VCSProvider) AllowedNamespaces() []string {
	if len(p.Namespaces) > 0 {
		return append([]string(nil), p.Namespaces...)
	}
	if p.Org != "" {
		return []string{p.Org}
	}
	return nil
}

func (p *VCSProvider) PrimaryNamespace() string {
	if len(p.Namespaces) > 0 {
		return p.Namespaces[0]
	}
	return p.Org
}

func (p *VCSProvider) Hints(ref moduleapi.PRRef) moduleapi.PRHints {
	p.mu.Lock()
	fns := append([]moduleapi.PRHintsFunc(nil), p.hints...)
	p.mu.Unlock()
	var merged moduleapi.PRHints
	for _, fn := range fns {
		h := fn(ref)
		if h.ProviderName != "" {
			merged.ProviderName = h.ProviderName
		}
		if h.ReadThreads != "" {
			merged.ReadThreads = h.ReadThreads
		}
		if h.Reply != "" {
			merged.Reply = h.Reply
		}
		if h.RequestReview != "" {
			merged.RequestReview = h.RequestReview
		}
		if h.Checks != "" {
			merged.Checks = h.Checks
		}
	}
	return merged
}

func (p *VCSProvider) HearsPipelines() bool {
	p.mu.Lock()
	hears := p.hearsPipelines
	p.mu.Unlock()
	return hears != nil && hears()
}

func (p *VCSProvider) HearsCheckSuites() bool {
	p.mu.Lock()
	hears := p.hears
	p.mu.Unlock()
	return hears != nil && hears()
}

func (p *VCSProvider) ResolvePRs(fn moduleapi.PRResolver) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.resolver = fn
}

func (p *VCSProvider) OpenPRs(opener moduleapi.PROpener) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.opener = opener
}

func (p *VCSProvider) RegisterHints(fn moduleapi.PRHintsFunc) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.hints = append(p.hints, fn)
}

func (p *VCSProvider) RegisterWorkloadTokens(src moduleapi.WorkloadTokenSource) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.workloadTokens = append(p.workloadTokens, src)
}

func (p *VCSProvider) PublishWorkloadSecret(_ context.Context, name string, owner *metav1.OwnerReference, data map[string][]byte) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.PublishSecretErr != nil {
		return p.PublishSecretErr
	}
	if p.workloadSecrets == nil {
		p.workloadSecrets = map[string]WorkloadSecretRecord{}
	}
	cloned := make(map[string][]byte, len(data))
	for k, v := range data {
		cloned[k] = slices.Clone(v)
	}
	var ownerCopy *metav1.OwnerReference
	if owner != nil {
		cp := *owner
		ownerCopy = &cp
	}
	p.workloadSecrets[name] = WorkloadSecretRecord{Owner: ownerCopy, Data: cloned}
	return nil
}

func (p *VCSProvider) DeleteWorkloadSecret(_ context.Context, name string) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.deletedSecrets = append(p.deletedSecrets, name)
	if p.DeleteSecretErr != nil {
		return p.DeleteSecretErr
	}
	delete(p.workloadSecrets, name)
	return nil
}

// WorkloadSecrets returns a snapshot of currently stored workload secrets by name.
func (p *VCSProvider) WorkloadSecrets() map[string]WorkloadSecretRecord {
	p.mu.Lock()
	defer p.mu.Unlock()
	out := make(map[string]WorkloadSecretRecord, len(p.workloadSecrets))
	for name, rec := range p.workloadSecrets {
		cloned := make(map[string][]byte, len(rec.Data))
		for k, v := range rec.Data {
			cloned[k] = slices.Clone(v)
		}
		var ownerCopy *metav1.OwnerReference
		if rec.Owner != nil {
			cp := *rec.Owner
			ownerCopy = &cp
		}
		out[name] = WorkloadSecretRecord{Owner: ownerCopy, Data: cloned}
	}
	return out
}

// DeletedWorkloadSecrets returns the Secret names passed to DeleteWorkloadSecret, in order.
func (p *VCSProvider) DeletedWorkloadSecrets() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]string(nil), p.deletedSecrets...)
}

// PRViewerRoles implements moduleapi.VCSProvider for a provider used without a Host.
func (p *VCSProvider) PRViewerRoles(fn moduleapi.PRViewerRoles) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.viewerRoles = fn
}

func (p *VCSProvider) Summons() []Summoned {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]Summoned(nil), p.summoned...)
}

func (p *VCSProvider) Links() []LinkedPR {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]LinkedPR(nil), p.links...)
}

func (p *VCSProvider) Alerts() []moduleapi.PRAlert {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]moduleapi.PRAlert(nil), p.alerts...)
}

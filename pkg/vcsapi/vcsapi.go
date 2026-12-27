// Package vcsapi is the provider-neutral version-control service contract offered by the
// active VCS provider module (GitHub, GitLab, Forgejo, ...) through Host.Services().
// Consumer modules depend on vcsapi rather than any host-specific client package.
package vcsapi

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
)

// ServiceName is the shared ServicePoint name a VCS provider module offers its Provider under.
const ServiceName = moduleapi.VCSService

var (
	// ErrOff is returned when no VCS provider module is active.
	ErrOff = errors.New("vcsapi: no VCS provider module is active")
	// ErrNotConnected is a person who has not connected an account on the active VCS provider.
	ErrNotConnected = errors.New("vcsapi: no VCS account connected")
	// ErrReconnect is a connected VCS account whose authorization expired or was revoked.
	ErrReconnect = errors.New("vcsapi: VCS authorization expired; reconnect in Settings")
	// ErrUnauthorized is a 401 response from the VCS host.
	ErrUnauthorized = moduleapi.ErrVCSUnauthorized
	// ErrForbidden is a 403 response from the VCS host.
	ErrForbidden = moduleapi.ErrVCSForbidden
	// ErrNotFound is a 404 response from the VCS host.
	ErrNotFound = errors.New("vcsapi: not found")
	// ErrConflict is a 409/422 conflict from the VCS host.
	ErrConflict = errors.New("vcsapi: conflict")
	// ErrRateLimited is a rate-limit refusal from the VCS host.
	ErrRateLimited = errors.New("vcsapi: rate limited")
	// ErrTooManyRepositories is returned when a person's accessible repository set exceeds
	// the token-scoping ceiling and the provider refuses to widen access to the whole org.
	ErrTooManyRepositories = errors.New("vcsapi: accessible repositories exceed token-scoping limit")
	// ErrAppOff is a deployment whose VCS provider has no workload-token app configured.
	ErrAppOff = errors.New("vcsapi: workload token minting is not configured")
	// ErrUnsupported is an optional capability the active VCS provider does not implement.
	ErrUnsupported = errors.New("vcsapi: operation not supported by active VCS provider")
)

// RefusedError is a rule-level refusal from the VCS host (e.g. branch protection,
// required reviews, stale head SHA) whose Reason can be shown to a person.
type RefusedError struct{ Reason string }

func (e *RefusedError) Error() string { return "vcsapi: refused: " + e.Reason }

// ProviderInfo describes the active VCS provider instance.
type ProviderInfo struct {
	ID               string   // stable provider id: "github", "gitlab", "forgejo"
	DisplayName      string   // human label: "GitHub", "GitLab"
	Host             string   // canonical hostname: "github.com", "gitlab.example.com"
	DefaultNamespace string   // configured org/group namespace, empty if unset
	NotConnectedCode string   // 428 error code; empty defaults to "vcs_not_connected"
	SettingsHint     string   // where a person connects their account in Settings
	PRURLPattern     string   // optional regex matching a PR/MR URL on this provider
	PRPathSegment    string   // path segment in PR URLs ("pull", "-/merge_requests", "pulls")
	BlobPathSegment  string   // path segment in file URLs ("blob", "-/blob")
	ImageHosts       []string // hostnames allowed for proxied PR/issue images
}

// CloneURL returns the HTTPS clone URL for repo ("owner/name" or "group/subgroup/name").
func (p ProviderInfo) CloneURL(repo string) string {
	host := strings.TrimSpace(p.Host)
	if host == "" {
		return ""
	}
	repo = strings.TrimPrefix(strings.TrimSuffix(strings.TrimSpace(repo), ".git"), "/")
	return fmt.Sprintf("https://%s/%s.git", host, repo)
}

// BlobURL returns the browser URL for path at ref in repo.
func (p ProviderInfo) BlobURL(repo, ref, filePath string) string {
	host := strings.TrimSpace(p.Host)
	if host == "" {
		return ""
	}
	seg := p.BlobPathSegment
	if seg == "" {
		seg = "blob"
	}
	return fmt.Sprintf("https://%s/%s/%s/%s/%s", host, strings.Trim(repo, "/"), seg, ref, strings.TrimPrefix(filePath, "/"))
}

// PRURL returns the browser URL for pull/merge request number in repo.
func (p ProviderInfo) PRURL(repo string, number int) string {
	host := strings.TrimSpace(p.Host)
	if host == "" {
		return ""
	}
	seg := p.PRPathSegment
	if seg == "" {
		seg = "pull"
	}
	return fmt.Sprintf("https://%s/%s/%s/%d", host, strings.Trim(repo, "/"), seg, number)
}

// Capabilities declares optional host features so provider-neutral UX (like pull-requests)
// can adapt without branching on provider names.
type Capabilities struct {
	CanAutoMerge        bool
	HasMergeQueue       bool
	HasViewedState      bool
	HasCommitStatus     bool
	HasCheckRuns        bool
	HasDeployments      bool
	HasRepoProvisioning bool
}

// Provider is the root service offered by the active VCS provider module.
// Frozen: new behaviour comes as optional interfaces detected by type assertion.
type Provider interface {
	Info() ProviderInfo
	Capabilities() Capabilities
	Reader() Reader
	Person() PersonVCS
	Tokens() WorkloadTokens
	RepoWriter() RepoWriter
	CI() CI
	Deployments() Deployments
	Hints(ref moduleapi.PRRef) moduleapi.PRHints
}

// None is the Provider when no VCS provider module is active.
type None struct{}

func (None) Info() ProviderInfo                      { return ProviderInfo{} }
func (None) Capabilities() Capabilities              { return Capabilities{} }
func (None) Reader() Reader                          { return nil }
func (None) Person() PersonVCS                       { return nonePerson{} }
func (None) Tokens() WorkloadTokens                  { return noneTokens{} }
func (None) RepoWriter() RepoWriter                  { return nil }
func (None) CI() CI                                  { return nil }
func (None) Deployments() Deployments                { return nil }
func (None) Hints(moduleapi.PRRef) moduleapi.PRHints { return moduleapi.PRHints{} }

type nonePerson struct{}

func (nonePerson) Account(context.Context, string) (PersonAccount, error) {
	return PersonAccount{}, ErrNotConnected
}

type noneTokens struct{}

func (noneTokens) For(context.Context, string, string, TokenOptions) (TokenSet, error) {
	return TokenSet{}, ErrAppOff
}

func (noneTokens) Publish(context.Context, string, string, TokenOptions, TokenSecret) (time.Time, error) {
	return time.Time{}, ErrAppOff
}

func (noneTokens) Revoke(context.Context, string) error          { return nil }
func (noneTokens) Author(context.Context, string) CommitAuthor   { return CommitAuthor{} }
func (noneTokens) Explain(context.Context, string, error) string { return "" }

var service = moduleapi.ServiceKey[Provider]{Name: ServiceName}

func offered(services moduleapi.ServicePoint) Provider {
	if p, ok := service.Use(services); ok {
		return p
	}
	return None{}
}

// Offer publishes p as the deployment's VCS provider, from a provider module's Provision.
func Offer(services moduleapi.ServicePoint, p Provider) { service.Offer(services, p) }

// Of returns a live Provider view that resolves the active VCS provider module on each call.
func Of(services moduleapi.ServicePoint) Provider { return lookup{services: services} }

// Resolve returns the active Provider and true when one is offered, else None and false.
func Resolve(services moduleapi.ServicePoint) (Provider, bool) {
	if p, ok := service.Use(services); ok {
		return p, true
	}
	return None{}, false
}

type lookup struct{ services moduleapi.ServicePoint }

func (l lookup) Info() ProviderInfo                          { return offered(l.services).Info() }
func (l lookup) Capabilities() Capabilities                  { return offered(l.services).Capabilities() }
func (l lookup) Reader() Reader                              { return offered(l.services).Reader() }
func (l lookup) Person() PersonVCS                           { return offered(l.services).Person() }
func (l lookup) Tokens() WorkloadTokens                      { return offered(l.services).Tokens() }
func (l lookup) RepoWriter() RepoWriter                      { return offered(l.services).RepoWriter() }
func (l lookup) CI() CI                                      { return offered(l.services).CI() }
func (l lookup) Deployments() Deployments                    { return offered(l.services).Deployments() }
func (l lookup) Hints(ref moduleapi.PRRef) moduleapi.PRHints { return offered(l.services).Hints(ref) }

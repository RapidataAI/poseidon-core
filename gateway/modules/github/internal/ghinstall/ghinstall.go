// Package ghinstall mints, caches, renews and revokes the GitHub App installation tokens a
// workload (a vessel, a module workload) and the gateway's own client use. The App key never leaves it.
package ghinstall

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/sync/errgroup"

	corev1 "k8s.io/api/core/v1"
	kerrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"
	"github.com/RapidataAI/poseidon-core/gateway/modules/github/internal/ghapp"
	"github.com/RapidataAI/poseidon-core/pkg/envutil"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
	"github.com/RapidataAI/poseidon-core/pkg/obs"
	"github.com/RapidataAI/poseidon-core/pkg/vcsapi"
)

const (
	renewBefore = 15 * time.Minute
	// renewAhead is how long before expiry Renew replaces a running vessel's tokens: earlier than
	// the vessel's own refresh, which asks 10-13 minutes before expiry.
	renewAhead = 20 * time.Minute
	// renewIdle is when Renew looks again at a key with no live tokens to renew.
	renewIdle = 5 * time.Minute
	// freshFloor answers a Fresh ask from a set minted this recently, so a loop cannot drain the App's rate limit.
	freshFloor = time.Minute
	// incompleteRetry is how soon a set the org installation refused is minted again.
	incompleteRetry   = 2 * time.Minute
	repoCacheTTL      = 10 * time.Minute
	secretKey         = "tokens"
	ownerKeysField    = "keys"
	ownerGenField     = "gen"
	vaultKind         = "ghtok"
	vaultOwnerKind    = "ghtok-owner"
	vaultOwnerGenKind = "ghtok-owner-gen"
	defaultHost       = "github.com"
	RepoScopeUser     = "owner"
	RepoScopeAll      = "installation"
	read              = "read"
	write             = "write"
)

var labelKey = poseidonv1alpha1.GroupVersion.Group + "/ghtokens"

// DefaultPermissions is what a vessel's token may do when the deployment sets none.
var DefaultPermissions = map[string]string{
	"contents": write, "issues": write, "metadata": read, "pull_requests": read,
	"actions": read, "checks": read, "statuses": read, "packages": read,
}

var readOnlyPermissions = map[string]string{"contents": read, "metadata": read}

// GatewayPermissions is what the gateway's own client mints with, narrowed to what each installation grants.
var GatewayPermissions = map[string]string{
	"metadata": read, "contents": read, "pull_requests": read, "issues": read,
	"checks": read, "actions": read, "statuses": write, "members": read,
}

const (
	// gatewayRetry and noInstallationRetry are how long a failed gateway mint is answered from memory.
	gatewayRetry        = time.Minute
	noInstallationRetry = 10 * time.Minute
)

// Config is the deployment's App setup; ConfigFromEnv returns nil when no App id is set.
type Config struct {
	AppID            string
	PrivateKey       []byte
	Permissions      map[string]string
	RepoScope        string
	AllowOrgFallback bool
	Org              string
	Host             string
	AuthorName       string
	AuthorEmail      string
	BaseURL          string
	Transport        http.RoundTripper
}

// ConfigFromEnv reads POSEIDON_GITHUB_APP_* and POSEIDON_GIT_AUTHOR_*.
func ConfigFromEnv(getenv func(string) string) (*Config, error) {
	id := strings.TrimSpace(getenv("POSEIDON_GITHUB_APP_ID"))
	if id == "" {
		return nil, nil
	}
	key := getenv("POSEIDON_GITHUB_APP_PRIVATE_KEY")
	if strings.TrimSpace(key) == "" {
		return nil, errors.New("ghinstall: POSEIDON_GITHUB_APP_PRIVATE_KEY is required when POSEIDON_GITHUB_APP_ID is set")
	}
	host := normalizeHost(cmp.Or(strings.TrimSpace(getenv("POSEIDON_VCS_HOST")), strings.TrimSpace(getenv("GITHUB_HOST"))))
	baseURL := strings.TrimRight(strings.TrimSpace(getenv("POSEIDON_GITHUB_API_BASE_URL")), "/")
	if baseURL == "" && host != defaultHost {
		baseURL = "https://" + host + "/api/v3"
	}
	cfg := &Config{
		AppID: id, PrivateKey: []byte(key), Permissions: maps.Clone(DefaultPermissions),
		RepoScope:   RepoScopeUser,
		Host:        host,
		BaseURL:     baseURL,
		AuthorName:  strings.TrimSpace(getenv("POSEIDON_GIT_AUTHOR_NAME")),
		AuthorEmail: strings.TrimSpace(getenv("POSEIDON_GIT_AUTHOR_EMAIL")),
	}
	if raw := strings.TrimSpace(getenv("POSEIDON_GITHUB_APP_PERMISSIONS")); raw != "" && raw != "{}" {
		var perms map[string]string
		if err := json.Unmarshal([]byte(raw), &perms); err != nil {
			return nil, fmt.Errorf("ghinstall: POSEIDON_GITHUB_APP_PERMISSIONS is not a JSON object of strings: %w", err)
		}
		cfg.Permissions = perms
	}
	switch scope := strings.TrimSpace(getenv("POSEIDON_GITHUB_APP_REPO_SCOPE")); scope {
	case "", RepoScopeUser:
	case RepoScopeAll:
		cfg.RepoScope = RepoScopeAll
	default:
		return nil, fmt.Errorf(
			"ghinstall: POSEIDON_GITHUB_APP_REPO_SCOPE %q is neither %q nor %q",
			scope, RepoScopeUser, RepoScopeAll,
		)
	}
	if raw := strings.TrimSpace(getenv("POSEIDON_GITHUB_APP_ALLOW_ORG_FALLBACK")); raw != "" {
		cfg.AllowOrgFallback = envutil.BoolValue(raw)
	} else {
		cfg.AllowOrgFallback = cfg.RepoScope != RepoScopeUser
	}
	return cfg, nil
}

func normalizeHost(raw string) string {
	h := strings.TrimRight(strings.TrimPrefix(strings.TrimPrefix(strings.TrimSpace(raw), "https://"), "http://"), "/")
	if h == "" {
		return defaultHost
	}
	return h
}

// UserToken is a person's App user-to-server token; ok is false when they connected none.
type UserToken func(ctx context.Context, ownerID string) (token string, ok bool, err error)

// Locker runs fn holding a cluster-wide lock on key; nil runs it unlocked (one replica).
type Locker func(ctx context.Context, key string, fn func(context.Context) error) error

// SecretPublisher writes and deletes workload-token Secrets in the sessions namespace.
type SecretPublisher interface {
	PublishWorkloadSecret(ctx context.Context, name string, owner *metav1.OwnerReference, data map[string][]byte) error
	DeleteWorkloadSecret(ctx context.Context, name string) error
}

// Option configures a Service constructed with NewWithVault.
type Option func(*Service)

// WithSecretPublisher wires core's workload-secret publisher into Publish and Revoke.
func WithSecretPublisher(p SecretPublisher) Option {
	return func(s *Service) { s.secrets = p }
}

// Service is the gateway's installation-token broker. A nil *Service is a deployment without an App.
type Service struct {
	vcsapi.UnimplementedWorkloadTokens
	cfg       Config
	app       *ghapp.App
	k8s       client.Client
	vault     moduleapi.SecretVault
	secrets   SecretPublisher
	namespace string
	sessions  string
	user      UserToken
	lock      Locker
	metrics   moduleapi.Metrics
	tokens    tokenMetrics
	log       *slog.Logger
	now       func() time.Time

	mu         sync.Mutex
	repos      map[string]repoEntry
	ownerKeys  map[string]map[string]struct{}
	ownerGen   map[string]uint64
	localEpoch map[string]uint64
	keyLocks   map[string]*keyLock
	author     *vcsapi.CommitAuthor
	gateway    map[string]*gatewayEntry
}

// ownerFence pairs the shared revocation generation with the replica-local eviction epoch.
type ownerFence struct {
	shared uint64
	local  uint64
}

type keyLock struct {
	sem  chan struct{}
	refs int
}

// gatewayEntry is one owner's gateway token, or why the last mint failed; mu serializes its mint.
type gatewayEntry struct {
	mu      sync.Mutex
	token   string
	expires time.Time
	err     error
	retryAt time.Time
}

type repoEntry struct {
	ids     []int64
	fetched time.Time
	fence   ownerFence
}

// New builds the broker backed by k8s Secrets in namespace (and Publish in sessions).
func New(
	cfg Config, k8s client.Client, namespace, sessions string,
	user UserToken, lock Locker, metrics moduleapi.Metrics,
) (*Service, error) {
	cfg.Host = normalizeHost(cfg.Host)
	app, err := newTracedApp(cfg, metrics)
	if err != nil {
		return nil, err
	}
	return &Service{cfg: cfg, app: app, k8s: k8s, namespace: namespace, sessions: sessions, user: user, lock: lock,
		metrics: metrics, tokens: newTokenMetrics(metrics), log: slog.Default(), now: time.Now, repos: map[string]repoEntry{},
		ownerKeys: map[string]map[string]struct{}{}, ownerGen: map[string]uint64{}, localEpoch: map[string]uint64{},
		keyLocks: map[string]*keyLock{}, gateway: map[string]*gatewayEntry{}}, nil
}

// NewWithVault builds the broker storing cached workload tokens in moduleapi.SecretVault.
func NewWithVault(
	cfg Config, vault moduleapi.SecretVault, user UserToken,
	lock Locker, metrics moduleapi.Metrics, opts ...Option,
) (*Service, error) {
	cfg.Host = normalizeHost(cfg.Host)
	app, err := newTracedApp(cfg, metrics)
	if err != nil {
		return nil, err
	}
	s := &Service{cfg: cfg, app: app, vault: vault, user: user, lock: lock,
		metrics: metrics, tokens: newTokenMetrics(metrics), log: slog.Default(), now: time.Now, repos: map[string]repoEntry{},
		ownerKeys: map[string]map[string]struct{}{}, ownerGen: map[string]uint64{}, localEpoch: map[string]uint64{},
		keyLocks: map[string]*keyLock{}, gateway: map[string]*gatewayEntry{}}
	for _, opt := range opts {
		if opt != nil {
			opt(s)
		}
	}
	return s, nil
}

// newTracedApp builds the App client whose every call (a mint, an installation lookup) is a client span.
func newTracedApp(cfg Config, metrics moduleapi.Metrics) (*ghapp.App, error) {
	app, err := ghapp.New(cfg.AppID, cfg.PrivateKey, cfg.BaseURL)
	if err != nil {
		return nil, err
	}
	rt := cfg.Transport
	if metrics != nil {
		rt = metrics.Transport(rt, "github")
	}
	app.HTTP.Transport = obs.TracedTransport(rt)
	return app, nil
}

// App returns the underlying GitHub App client; nil on a nil Service.
func (s *Service) App() *ghapp.App {
	if s == nil {
		return nil
	}
	return s.app
}

// Host returns the configured GitHub hostname (default "github.com").
func (s *Service) Host() string {
	if s == nil {
		return defaultHost
	}
	return normalizeHost(s.cfg.Host)
}

// cached is what one workload's Secret holds.
type cached struct {
	OwnerID  string        `json:"email"` // the stored key stays "email"; it holds a users.id
	ReadOnly bool          `json:"readOnly"`
	Primary  string        `json:"primary"`
	OwnerGen uint64        `json:"ownerGen,omitempty"`
	Tokens   []cachedToken `json:"tokens"`
	// Superseded are renewed-away tokens still unexpired, kept so Revoke reaches them too.
	Superseded []cachedToken `json:"superseded,omitempty"`
	// Published is the sessions-namespace Secret Publish keeps for this key, deleted on Revoke.
	Published string `json:"published,omitempty"`
	// RetryAt is set when the org installation refused the mint: the set is minted again from then.
	RetryAt time.Time `json:"retryAt,omitzero"`
}

type cachedToken struct {
	Account      string    `json:"account"`
	Installation int64     `json:"installation"`
	Token        string    `json:"token"`
	ExpiresAt    time.Time `json:"expiresAt"`
}

func (c cached) expiry() time.Time {
	var min time.Time
	for _, t := range c.Tokens {
		if min.IsZero() || t.ExpiresAt.Before(min) {
			min = t.ExpiresAt
		}
	}
	return min
}

// due is when the workload should ask again: the earliest expiry, or sooner for a set missing the org.
func (c cached) due() time.Time {
	if exp := c.expiry(); c.RetryAt.IsZero() || exp.Before(c.RetryAt) {
		return exp
	}
	return c.RetryAt
}

func (c cached) has(account string) bool {
	return slices.ContainsFunc(c.Tokens, func(t cachedToken) bool { return strings.EqualFold(t.Account, account) })
}

func (c cached) set(host string) vcsapi.TokenSet {
	set := vcsapi.TokenSet{
		Provider:    "github",
		Host:        host,
		Username:    "x-access-token",
		ByNamespace: map[string]string{},
		ExpiresAt:   c.due(),
		Env:         map[string]string{"GH_HOST": host},
	}
	for _, t := range c.Tokens {
		set.ByNamespace[t.Account] = t.Token
		if t.Account == c.Primary {
			set.Primary = t.Token
		}
	}
	if set.Primary != "" {
		set.Env["GITHUB_TOKEN"] = set.Primary
		set.Env["GH_TOKEN"] = set.Primary
	}
	return set
}

// SecretName is the Secret holding key's tokens.
func SecretName(key string) string {
	sum := sha256.Sum256([]byte(key))
	return "poseidon-ghtok-" + hex.EncodeToString(sum[:])[:20]
}

// ErrNoInstallation is a person the App reaches no repository for.
var ErrNoInstallation = errors.New("ghinstall: the GitHub App reaches no repository for this person")

// For implements vcsapi.WorkloadTokens.
func (s *Service) For(ctx context.Context, key, ownerID string, opt vcsapi.TokenOptions) (vcsapi.TokenSet, error) {
	if s == nil {
		return vcsapi.TokenSet{}, vcsapi.ErrAppOff
	}
	var out vcsapi.TokenSet
	err := s.locked(ctx, key, func(ctx context.Context) error {
		entry, _, err := s.forLocked(ctx, key, ownerID, opt, renewBefore)
		if err != nil {
			return err
		}
		out = entry.set(s.Host())
		return nil
	})
	if err != nil && out.Primary != "" {
		s.log.WarnContext(ctx, "github tokens: serving tokens despite a lock error", "key", key, "err", err)
		return out, nil
	}
	return out, err
}

// Renew replaces key's live tokens once they expire within renewAhead, for the owner they were
// minted for, so the workload's next ask is served from the cache. It never creates an entry: a key
// that was revoked, never asked for, or whose tokens already expired is left to the workload's own
// ask. It returns when to look at key again.
func (s *Service) Renew(ctx context.Context, key, ownerID string) (time.Time, error) {
	if s == nil {
		return time.Time{}, vcsapi.ErrAppOff
	}
	var next time.Time
	err := s.locked(ctx, key, func(ctx context.Context) error {
		prev, found, err := s.read(ctx, key)
		if err != nil {
			return err
		}
		now := s.now()
		if !found || prev.OwnerID != ownerID || len(prev.Tokens) == 0 || !now.Before(prev.expiry()) {
			next = now.Add(renewIdle)
			return nil
		}
		fence, err := s.readOwnerFence(ctx, ownerID)
		if err != nil {
			return err
		}
		if prev.OwnerGen < fence.shared {
			// The owner's grants were revoked since: the workload's own ask decides what comes next.
			next = now.Add(renewIdle)
			return nil
		}
		next = prev.expiry().Add(-renewAhead)
		if !prev.RetryAt.IsZero() && prev.RetryAt.Before(next) {
			next = prev.RetryAt
		}
		if now.Before(next) {
			return nil
		}
		entry, _, err := s.forLocked(ctx, key, ownerID, vcsapi.TokenOptions{ReadOnly: prev.ReadOnly}, renewAhead)
		if err != nil {
			return err
		}
		next = entry.expiry().Add(-renewAhead)
		if !entry.RetryAt.IsZero() && entry.RetryAt.Before(next) {
			next = entry.RetryAt
		}
		return nil
	})
	return next, err
}

func isHardMintRefusal(err error) bool {
	return errors.Is(err, vcsapi.ErrTooManyRepositories) ||
		errors.Is(err, vcsapi.ErrNotConnected) ||
		errors.Is(err, vcsapi.ErrReconnect) ||
		errors.Is(err, ErrNoInstallation)
}

// forLocked serves key's cached tokens while they outlive within, else mints and stores new ones.
func (s *Service) forLocked(
	ctx context.Context, key, ownerID string, opt vcsapi.TokenOptions, within time.Duration,
) (cached, ownerFence, error) {
	prev, found, err := s.read(ctx, key)
	if err != nil {
		return cached{}, ownerFence{}, err
	}
	start, err := s.readOwnerFence(ctx, ownerID)
	if err != nil {
		return cached{}, ownerFence{}, err
	}
	if found && ownerID != "" && prev.OwnerID == ownerID && prev.OwnerGen < start.shared {
		s.purgeCachedKey(ctx, key, ownerID, prev, "stale owner generation")
		prev, found = cached{}, false
	}
	opt.Fresh = opt.Fresh && (!found || !s.now().Add(time.Hour-freshFloor).Before(prev.expiry()))
	if s.canReuseCached(prev, found, ownerID, opt, start, within) {
		s.rememberOwnerKey(ownerID, key)
		return prev, start, nil
	}
	if err := s.verifyOwnerFence(ctx, ownerID, start); err != nil {
		return cached{}, ownerFence{}, err
	}
	next, orgErr, err := s.mint(ctx, ownerID, opt)
	if err != nil {
		s.tokens.record(ctx, tokenError, opt.ReadOnly)
		if s.canServeFallback(ctx, prev, found, ownerID, opt, start, err) {
			s.log.WarnContext(ctx, "github tokens: renewal failed; serving the unexpired tokens",
				"key", key, "err", err)
			return prev, start, nil
		}
		return cached{}, ownerFence{}, err
	}
	if orgErr != nil {
		// A set without the org reaches none of its repos, so it never stands in for one that does.
		s.tokens.record(ctx, tokenError, opt.ReadOnly)
		if prev.has(s.cfg.Org) && s.canServeFallback(ctx, prev, found, ownerID, opt, start, orgErr) {
			s.log.WarnContext(ctx, "github tokens: renewal missed the org installation; serving the unexpired tokens",
				"key", key, "org", s.cfg.Org, "err", orgErr)
			s.revokeAll(context.WithoutCancel(ctx), key, next, "incomplete renewal")
			return prev, start, nil
		}
		next.RetryAt = s.now().Add(incompleteRetry)
		s.log.WarnContext(ctx, "github tokens: minted without the org installation; minting again soon",
			"key", key, "org", s.cfg.Org, "retryAt", next.RetryAt, "err", orgErr)
	}
	next.OwnerID, next.ReadOnly, next.OwnerGen, next.Published = ownerID, opt.ReadOnly, start.shared, prev.Published
	if err := s.verifyOwnerFence(ctx, ownerID, start); err != nil {
		s.revokeAll(context.WithoutCancel(ctx), key, next, "owner revoked during mint")
		return cached{}, ownerFence{}, err
	}
	if found && prev.OwnerID == ownerID {
		next.Superseded = s.collectUnexpiredTokens(prev)
	}
	if err := s.write(ctx, key, next); err != nil {
		// The superseded set still serves the workload until it asks again: revoke only the new one.
		s.revokeAll(context.WithoutCancel(ctx), key, cached{OwnerID: next.OwnerID, ReadOnly: next.ReadOnly, Tokens: next.Tokens}, "unstored")
		return cached{}, ownerFence{}, err
	}
	event := tokenMint
	if found && prev.OwnerID == ownerID {
		event = tokenRenew
	} else if found {
		s.untrackOwnerKey(ctx, prev.OwnerID, key)
		s.revokeAll(ctx, key, prev, "owner changed")
	}
	s.trackOwnerKey(ctx, ownerID, key)
	if err := s.verifyOwnerFence(ctx, ownerID, start); err != nil {
		s.purgeCachedKey(ctx, key, ownerID, next, "owner revoked during store")
		return cached{}, ownerFence{}, err
	}
	s.audit(ctx, event, key, next)
	return next, start, nil
}

func (s *Service) purgeCachedKey(ctx context.Context, key, ownerID string, entry cached, reason string) {
	rctx := context.WithoutCancel(ctx)
	s.revokeAll(rctx, key, entry, reason)
	if entry.Published != "" {
		_ = s.deletePublishedSecret(rctx, entry.Published)
	}
	_ = s.deleteStored(rctx, key)
	s.untrackOwnerKey(rctx, ownerID, key)
}

func (s *Service) verifyOwnerFence(ctx context.Context, ownerID string, start ownerFence) error {
	if ownerID == "" {
		return nil
	}
	cur, err := s.readOwnerFence(ctx, ownerID)
	if err != nil {
		return err
	}
	if cur != start {
		return vcsapi.ErrNotConnected
	}
	return nil
}

func (s *Service) canReuseCached(
	prev cached, found bool, ownerID string, opt vcsapi.TokenOptions, start ownerFence, within time.Duration,
) bool {
	if opt.Fresh || !found || prev.OwnerID != ownerID || prev.ReadOnly != opt.ReadOnly || len(prev.Tokens) == 0 {
		return false
	}
	if !s.now().Add(within).Before(prev.expiry()) {
		return false
	}
	if !prev.RetryAt.IsZero() && !s.now().Before(prev.RetryAt) {
		return false
	}
	return ownerID == "" || s.localOwnerEpoch(ownerID) == start.local
}

func (s *Service) canServeFallback(
	ctx context.Context, prev cached, found bool, ownerID string,
	opt vcsapi.TokenOptions, start ownerFence, mintErr error,
) bool {
	if isHardMintRefusal(mintErr) || !found || prev.OwnerID != ownerID || prev.ReadOnly != opt.ReadOnly {
		return false
	}
	if len(prev.Tokens) == 0 || !s.now().Before(prev.expiry()) {
		return false
	}
	cur, err := s.readOwnerFence(ctx, ownerID)
	return err == nil && cur == start && prev.OwnerGen >= cur.shared
}

func (s *Service) collectUnexpiredTokens(prev cached) []cachedToken {
	now := s.now()
	var out []cachedToken
	for _, t := range prev.Tokens {
		if now.Before(t.ExpiresAt) {
			out = append(out, t)
		}
	}
	for _, t := range prev.Superseded {
		if now.Before(t.ExpiresAt) {
			out = append(out, t)
		}
	}
	return out
}

// Org is the owner a request naming none acts on.
func (s *Service) Org() string { return s.cfg.Org }

// GatewayToken is an installation token for the gateway's own calls on owner's resources, kept in
// memory and renewed before it expires; ErrNoInstallation when the App is not installed there.
func (s *Service) GatewayToken(ctx context.Context, owner string) (string, error) {
	if s == nil {
		return "", vcsapi.ErrAppOff
	}
	owner = strings.TrimSpace(cmp.Or(owner, s.cfg.Org))
	if owner == "" {
		return "", ErrNoInstallation
	}
	key := strings.ToLower(owner)
	s.mu.Lock()
	e := s.gateway[key]
	if e == nil {
		e = &gatewayEntry{}
		s.gateway[key] = e
	}
	s.mu.Unlock()

	e.mu.Lock()
	defer e.mu.Unlock()
	now := s.now()
	live := e.token != "" && now.Before(e.expires)
	switch {
	case live && now.Add(renewBefore).Before(e.expires):
		return e.token, nil
	case e.err != nil && now.Before(e.retryAt):
		if live {
			return e.token, nil
		}
		return "", e.err
	}
	tok, err := s.mintGateway(ctx, owner)
	if err != nil {
		if ctx.Err() == nil {
			e.err, e.retryAt = err, now.Add(gatewayRetry)
			if errors.Is(err, ErrNoInstallation) {
				e.retryAt = now.Add(noInstallationRetry)
			} else {
				s.log.WarnContext(ctx, "github token: gateway mint failed", "account", owner, "error", err)
			}
		}
		if live {
			return e.token, nil
		}
		return "", err
	}
	e.token, e.expires, e.err = tok.Token, tok.ExpiresAt, nil
	return e.token, nil
}

func (s *Service) mintGateway(ctx context.Context, owner string) (ghapp.Token, error) {
	inst, err := s.app.InstallationForAccount(ctx, owner)
	if ghapp.IsStatus(err, http.StatusNotFound) {
		return ghapp.Token{}, fmt.Errorf("%w: the App is not installed on %s", ErrNoInstallation, owner)
	}
	if err != nil {
		return ghapp.Token{}, fmt.Errorf("ghinstall: find the installation on %s: %w", owner, err)
	}
	tok, err := s.app.Mint(ctx, inst.ID, nil, s.granted(ctx, inst, GatewayPermissions))
	if err != nil {
		return ghapp.Token{}, fmt.Errorf("ghinstall: gateway mint for %s: %w", owner, err)
	}
	s.log.InfoContext(ctx, "github token: gateway mint", "installation", inst.ID, "account", inst.Account.Login,
		"expiresAt", tok.ExpiresAt)
	return tok, nil
}

// Revoke implements vcsapi.WorkloadTokens.
func (s *Service) Revoke(ctx context.Context, key string) error {
	if s == nil {
		return nil
	}
	return s.revokeKey(ctx, key, "")
}

// RevokeOwner revokes every cached workload token owned by ownerID and clears its repo cache.
func (s *Service) RevokeOwner(ctx context.Context, ownerID string) error {
	if s == nil {
		return nil
	}
	if ownerID == "" {
		return nil
	}
	var errs []error
	if _, err := s.bumpSharedOwnerGeneration(ctx, ownerID); err != nil {
		errs = append(errs, err)
	}
	keys := s.collectOwnerKeys(ctx, ownerID)
	for _, key := range keys {
		if err := s.revokeKey(ctx, key, ownerID); err != nil {
			errs = append(errs, err)
		}
	}
	if len(errs) == 0 && s.vault != nil && len(keys) > 0 {
		s.updateVaultOwnerKeys(ctx, ownerID, func(cur []string) []string {
			return slices.DeleteFunc(cur, func(k string) bool { return slices.Contains(keys, k) })
		})
	}
	return errors.Join(errs...)
}

func parseOwnerGen(raw []byte) uint64 {
	n, err := strconv.ParseUint(strings.TrimSpace(string(raw)), 10, 64)
	if err != nil {
		return 0
	}
	return n
}

func (s *Service) ownerGeneration(ownerID string) uint64 {
	if ownerID == "" {
		return 0
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.ownerGen[ownerID]
}

func (s *Service) localOwnerEpoch(ownerID string) uint64 {
	if ownerID == "" {
		return 0
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.localEpoch[ownerID]
}

func (s *Service) currentLocalFence(ownerID string) ownerFence {
	if ownerID == "" {
		return ownerFence{}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return ownerFence{shared: s.ownerGen[ownerID], local: s.localEpoch[ownerID]}
}

func (s *Service) readOwnerFence(ctx context.Context, ownerID string) (ownerFence, error) {
	if ownerID == "" {
		return ownerFence{}, nil
	}
	local := s.localOwnerEpoch(ownerID)
	if s.vault == nil {
		return ownerFence{shared: s.ownerGeneration(ownerID), local: local}, nil
	}
	cur, ok, err := s.vault.Get(ctx, vaultOwnerGenKind, ownerID)
	if err != nil {
		return ownerFence{}, fmt.Errorf("ghinstall: read owner generation: %w", err)
	}
	var shared uint64
	if ok {
		shared = parseOwnerGen(cur.Data[ownerGenField])
	}
	prefix := ownerID + "/"
	s.mu.Lock()
	if shared > s.ownerGen[ownerID] {
		s.ownerGen[ownerID] = shared
		for k := range s.repos {
			if strings.HasPrefix(k, prefix) {
				delete(s.repos, k)
			}
		}
	}
	s.mu.Unlock()
	return ownerFence{shared: shared, local: local}, nil
}

func (s *Service) bumpSharedOwnerGeneration(ctx context.Context, ownerID string) (uint64, error) {
	if ownerID == "" {
		return 0, nil
	}
	s.EvictOwnerCache(ownerID)
	if s.vault == nil {
		s.mu.Lock()
		s.ownerGen[ownerID]++
		got := s.ownerGen[ownerID]
		s.mu.Unlock()
		return got, nil
	}
	for range 10 {
		cur, ok, err := s.vault.Get(ctx, vaultOwnerGenKind, ownerID)
		if err != nil {
			return 0, fmt.Errorf("ghinstall: read owner generation: %w", err)
		}
		var vaultGen uint64
		ver := ""
		if ok {
			ver = cur.Version
			vaultGen = parseOwnerGen(cur.Data[ownerGenField])
		}
		next := vaultGen + 1
		err = s.vault.Put(ctx, moduleapi.VaultEntry{
			Kind:    vaultOwnerGenKind,
			UserID:  ownerID,
			Data:    map[string][]byte{ownerGenField: []byte(strconv.FormatUint(next, 10))},
			Version: ver,
		})
		if errors.Is(err, moduleapi.ErrVaultConflict) {
			continue
		}
		if err != nil {
			return 0, fmt.Errorf("ghinstall: bump owner generation: %w", err)
		}
		s.mu.Lock()
		if next > s.ownerGen[ownerID] {
			s.ownerGen[ownerID] = next
		}
		s.mu.Unlock()
		return next, nil
	}
	return 0, errors.New("ghinstall: bump owner generation: conflict retry limit exceeded")
}

// ClearRepoCache drops cached per-installation repo listings for ownerID without bumping fences.
func (s *Service) ClearRepoCache(ownerID string) {
	if s == nil {
		return
	}
	if ownerID == "" {
		return
	}
	prefix := ownerID + "/"
	s.mu.Lock()
	for k := range s.repos {
		if strings.HasPrefix(k, prefix) {
			delete(s.repos, k)
		}
	}
	s.mu.Unlock()
}

// EvictOwnerCache bumps localEpoch and drops cached per-installation repo listings on this replica.
func (s *Service) EvictOwnerCache(ownerID string) {
	if s == nil {
		return
	}
	if ownerID == "" {
		return
	}
	prefix := ownerID + "/"
	s.mu.Lock()
	s.localEpoch[ownerID]++
	for k := range s.repos {
		if strings.HasPrefix(k, prefix) {
			delete(s.repos, k)
		}
	}
	s.mu.Unlock()
}

func (s *Service) revokeKey(ctx context.Context, key, matchOwner string) error {
	return s.locked(ctx, key, func(ctx context.Context) error {
		prev, found, err := s.read(ctx, key)
		if err != nil || !found {
			return err
		}
		if matchOwner != "" && prev.OwnerID != matchOwner {
			return nil
		}
		s.revokeAll(ctx, key, prev, "revoked")
		if prev.Published != "" {
			if err := s.deletePublishedSecret(ctx, prev.Published); err != nil {
				return err
			}
		}
		if err := s.deleteStored(ctx, key); err != nil {
			return err
		}
		s.untrackOwnerKey(ctx, prev.OwnerID, key)
		return nil
	})
}

func (s *Service) deletePublishedSecret(ctx context.Context, name string) error {
	if s.secrets != nil {
		return s.secrets.DeleteWorkloadSecret(ctx, name)
	}
	if s.k8s != nil {
		return s.deleteSecret(ctx, s.sessions, name)
	}
	return nil
}

func (s *Service) rememberOwnerKey(ownerID, key string) {
	if ownerID == "" || key == "" {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.ownerKeys[ownerID] == nil {
		s.ownerKeys[ownerID] = map[string]struct{}{}
	}
	s.ownerKeys[ownerID][key] = struct{}{}
}

func (s *Service) trackOwnerKey(ctx context.Context, ownerID, key string) {
	if ownerID == "" || key == "" {
		return
	}
	s.rememberOwnerKey(ownerID, key)
	if s.vault == nil {
		return
	}
	s.updateVaultOwnerKeys(ctx, ownerID, func(keys []string) []string {
		if slices.Contains(keys, key) {
			return keys
		}
		return append(keys, key)
	})
}

func (s *Service) untrackOwnerKey(ctx context.Context, ownerID, key string) {
	if ownerID == "" || key == "" {
		return
	}
	s.mu.Lock()
	if set := s.ownerKeys[ownerID]; set != nil {
		delete(set, key)
		if len(set) == 0 {
			delete(s.ownerKeys, ownerID)
		}
	}
	s.mu.Unlock()
	if s.vault == nil {
		return
	}
	s.updateVaultOwnerKeys(ctx, ownerID, func(keys []string) []string {
		return slices.DeleteFunc(keys, func(k string) bool { return k == key })
	})
}

func (s *Service) updateVaultOwnerKeys(ctx context.Context, ownerID string, mutate func([]string) []string) {
	for range 5 {
		cur, ok, err := s.vault.Get(ctx, vaultOwnerKind, ownerID)
		if err != nil {
			return
		}
		var keys []string
		ver := ""
		if ok {
			ver = cur.Version
			_ = json.Unmarshal(cur.Data[ownerKeysField], &keys)
		}
		next := mutate(keys)
		if len(next) == 0 {
			if ok {
				_ = s.vault.Delete(ctx, vaultOwnerKind, ownerID)
			}
			return
		}
		raw, err := json.Marshal(next)
		if err != nil {
			return
		}
		err = s.vault.Put(ctx, moduleapi.VaultEntry{
			Kind:    vaultOwnerKind,
			UserID:  ownerID,
			Data:    map[string][]byte{ownerKeysField: raw},
			Version: ver,
		})
		if errors.Is(err, moduleapi.ErrVaultConflict) {
			continue
		}
		return
	}
}

func (s *Service) collectOwnerKeys(ctx context.Context, ownerID string) []string {
	set := map[string]struct{}{}
	s.mu.Lock()
	for k := range s.ownerKeys[ownerID] {
		set[k] = struct{}{}
	}
	s.mu.Unlock()
	if s.vault != nil {
		if cur, ok, err := s.vault.Get(ctx, vaultOwnerKind, ownerID); err == nil && ok {
			var keys []string
			if json.Unmarshal(cur.Data[ownerKeysField], &keys) == nil {
				for _, k := range keys {
					if k != "" {
						set[k] = struct{}{}
					}
				}
			}
		}
	}
	if s.k8s != nil {
		var list corev1.SecretList
		listOpts := []client.ListOption{client.InNamespace(s.namespace), client.MatchingLabels{labelKey: "true"}}
		if err := s.k8s.List(ctx, &list, listOpts...); err == nil {
			for _, sec := range list.Items {
				var c cached
				if json.Unmarshal(sec.Data[secretKey], &c) == nil && c.OwnerID == ownerID {
					if k := sec.Annotations[labelKey+"-key"]; k != "" {
						set[k] = struct{}{}
					}
				}
			}
		}
	}
	return slices.Sorted(maps.Keys(set))
}

func (s *Service) revokeAll(ctx context.Context, key string, c cached, reason string) {
	now := s.now()
	for _, t := range append(c.Tokens, c.Superseded...) {
		if !t.ExpiresAt.IsZero() && !now.Before(t.ExpiresAt) {
			continue // GitHub answers a revoke of an expired token with 401.
		}
		if err := s.app.Revoke(ctx, t.Token); err != nil {
			s.log.WarnContext(ctx, "github token: revoke failed; it expires on its own",
				"key", key, "installation", t.Installation, "account", t.Account, "expiresAt", t.ExpiresAt, "error", err)
			continue
		}
		s.tokens.record(ctx, tokenRevoke, c.ReadOnly)
		s.log.InfoContext(ctx, "github token: revoked", "key", key, "owner", c.OwnerID, "installation", t.Installation,
			"account", t.Account, "reason", reason)
	}
}

func (s *Service) audit(ctx context.Context, event, key string, c cached) {
	perms := s.permissions(c.ReadOnly)
	names := slices.Sorted(maps.Keys(perms))
	scope := make([]string, 0, len(names))
	for _, n := range names {
		scope = append(scope, n+":"+perms[n])
	}
	for _, t := range c.Tokens {
		s.tokens.record(ctx, event, c.ReadOnly)
		s.log.InfoContext(ctx, "github token: "+event, "key", key, "owner", c.OwnerID, "installation", t.Installation,
			"account", t.Account, "repoScope", s.cfg.RepoScope, "permissions", strings.Join(scope, ","),
			"expiresAt", t.ExpiresAt)
	}
}

func (s *Service) permissions(readOnly bool) map[string]string {
	if readOnly {
		return readOnlyPermissions
	}
	return s.cfg.Permissions
}

// granted narrows want to what inst accepted, so an installation that has not accepted a newer
// permission still gets a token; what it lacks is logged.
func (s *Service) granted(ctx context.Context, inst ghapp.Installation, want map[string]string) map[string]string {
	if inst.Permissions == nil {
		return want
	}
	out := make(map[string]string, len(want))
	var missing []string
	for k, v := range want {
		switch g := inst.Permissions[k]; {
		case g == "":
			missing = append(missing, k+":"+v)
		case v == write && g == read:
			out[k] = read
			missing = append(missing, k+":"+v)
		default:
			out[k] = v
		}
	}
	if len(missing) > 0 {
		slices.Sort(missing)
		s.log.WarnContext(ctx, "github token: installation lacks permissions; minting without them",
			"installation", inst.ID, "account", inst.Account.Login, "missing", strings.Join(missing, ","))
	}
	return out
}

// target is one installation to mint for, with the repos to narrow it to (nil: all).
type target struct {
	inst  ghapp.Installation
	repos []int64
	// listCached: repos came from this replica's cache, so a repo since deleted or moved may be in it.
	listCached bool
}

// mint mints for every installation the person reaches. orgErr is the org installation's refusal
// when others still minted; err is set only when none did.
func (s *Service) mint(ctx context.Context, ownerID string, opt vcsapi.TokenOptions) (c cached, orgErr, err error) {
	readOnly := opt.ReadOnly
	targets, userTok, err := s.targets(ctx, ownerID, opt.Fresh)
	if err != nil {
		return cached{}, nil, err
	}
	mintOne := func(t target) (cachedToken, error) {
		perms := s.granted(ctx, t.inst, s.permissions(readOnly))
		tok, err := s.app.Mint(ctx, t.inst.ID, t.repos, perms)
		if err != nil {
			return cachedToken{}, fmt.Errorf("ghinstall: mint for %s: %w", t.inst.Account.Login, err)
		}
		return cachedToken{Account: t.inst.Account.Login, Installation: t.inst.ID,
			Token: tok.Token, ExpiresAt: tok.ExpiresAt}, nil
	}
	type mintRes struct {
		tok cachedToken
		err error
	}
	results := make([]mintRes, len(targets))
	var wg sync.WaitGroup
	for i, t := range targets {
		wg.Go(func() { results[i].tok, results[i].err = mintOne(t) })
	}
	wg.Wait()

	var firstErr error
	for i, r := range results {
		t := targets[i]
		if r.err != nil && t.listCached && ghapp.IsStatus(r.err, http.StatusUnprocessableEntity) {
			// GitHub refuses the whole mint over one repo deleted or moved since the list was cached: list once more.
			ids, _, lerr := s.ownerRepos(ctx, ownerID, userTok, t.inst, true)
			switch {
			case lerr != nil:
			case len(ids) == 0:
				continue
			case !sameIDs(ids, t.repos):
				s.log.InfoContext(ctx, "github token: cached repo list was stale; minting again", "owner", ownerID,
					"installation", t.inst.ID, "account", t.inst.Account.Login, "cached", len(t.repos), "listed", len(ids))
				t.repos = ids
				r.tok, r.err = mintOne(t)
			}
		}
		if r.err != nil {
			// One installation GitHub refuses must not cost the person every other one.
			s.log.WarnContext(ctx, "github token: installation skipped", "owner", ownerID,
				"installation", t.inst.ID, "account", t.inst.Account.Login, "error", r.err)
			firstErr = cmp.Or(firstErr, r.err)
			if s.cfg.Org != "" && strings.EqualFold(t.inst.Account.Login, s.cfg.Org) {
				orgErr = r.err
			}
			continue
		}
		c.Tokens = append(c.Tokens, r.tok)
	}
	if len(c.Tokens) == 0 {
		return cached{}, nil, cmp.Or(firstErr, ErrNoInstallation)
	}
	c.Primary = c.Tokens[0].Account
	for _, t := range c.Tokens {
		if strings.EqualFold(t.Account, s.cfg.Org) {
			c.Primary = t.Account
		}
	}
	return c, orgErr, nil
}

func sameIDs(a, b []int64) bool {
	a, b = slices.Clone(a), slices.Clone(b)
	slices.Sort(a)
	slices.Sort(b)
	return slices.Equal(a, b)
}

// targets returns installations the person reaches; lookup errors fail closed, and unconnected
// users fall back to the org installation only when AllowOrgFallback is enabled.
func (s *Service) targets(ctx context.Context, ownerID string, fresh bool) (_ []target, userTok string, _ error) {
	connected := false
	if s.user != nil && ownerID != "" {
		tok, ok, err := s.user(ctx, ownerID)
		if err != nil {
			return nil, "", fmt.Errorf("ghinstall: resolve owner credential: %w", err)
		}
		userTok, connected = tok, ok && tok != ""
	}
	if !connected {
		if !s.cfg.AllowOrgFallback || s.cfg.Org == "" {
			return nil, "", ErrNoInstallation
		}
		inst, err := s.app.InstallationForAccount(ctx, s.cfg.Org)
		if ghapp.IsStatus(err, http.StatusNotFound) {
			return nil, "", fmt.Errorf("%w: the App is not installed on %s", ErrNoInstallation, s.cfg.Org)
		}
		if err != nil {
			return nil, "", err
		}
		return []target{{inst: inst}}, "", nil
	}
	insts, err := s.app.UserInstallations(ctx, userTok)
	if err != nil {
		if ghapp.IsStatus(err, http.StatusUnauthorized) || ghapp.IsStatus(err, http.StatusForbidden) {
			return nil, "", fmt.Errorf("%w: list the owner's installations: %w", vcsapi.ErrReconnect, err)
		}
		return nil, "", fmt.Errorf("ghinstall: list the owner's installations: %w", err)
	}
	sort.Slice(insts, func(i, j int) bool { return insts[i].Account.Login < insts[j].Account.Login })
	if s.cfg.RepoScope != RepoScopeUser {
		out := make([]target, len(insts))
		for i, inst := range insts {
			out[i] = target{inst: inst}
		}
		return out, userTok, nil
	}
	repoIDs := make([][]int64, len(insts))
	fromCache := make([]bool, len(insts))
	overflowErrs := make([]error, len(insts))
	g, gctx := errgroup.WithContext(ctx)
	for i, inst := range insts {
		g.Go(func() error {
			ids, hit, err := s.ownerRepos(gctx, ownerID, userTok, inst, fresh)
			if errors.Is(err, vcsapi.ErrTooManyRepositories) {
				if s.cfg.Org != "" && strings.EqualFold(inst.Account.Login, s.cfg.Org) {
					return err
				}
				s.log.WarnContext(gctx, "github token: installation exceeds repo limit; skipping",
					"owner", ownerID, "installation", inst.ID, "account", inst.Account.Login, "limit", ghapp.MaxRepositories)
				overflowErrs[i] = err
				return nil
			}
			if err != nil {
				return err
			}
			repoIDs[i], fromCache[i] = ids, hit
			return nil
		})
	}
	if err := g.Wait(); err != nil {
		return nil, "", err
	}
	var firstOverflow error
	out := make([]target, 0, len(insts))
	for i, inst := range insts {
		if overflowErrs[i] != nil {
			firstOverflow = cmp.Or(firstOverflow, overflowErrs[i])
			continue
		}
		ids := repoIDs[i]
		if ids != nil && len(ids) == 0 {
			continue
		}
		out = append(out, target{inst: inst, repos: ids, listCached: fromCache[i]})
	}
	if len(out) == 0 && firstOverflow != nil {
		return nil, "", firstOverflow
	}
	return out, userTok, nil
}

// ownerRepos returns the repo ids the person reaches in inst, and whether they came from the cache,
// failing closed past ghapp.MaxRepositories.
func (s *Service) ownerRepos(
	ctx context.Context, ownerID, userTok string, inst ghapp.Installation, fresh bool,
) (_ []int64, fromCache bool, _ error) {
	ck := fmt.Sprintf("%s/%d", ownerID, inst.ID)
	start := s.currentLocalFence(ownerID)
	s.mu.Lock()
	e, ok := s.repos[ck]
	s.mu.Unlock()
	if ok && !fresh && e.fence == start && s.now().Sub(e.fetched) < repoCacheTTL {
		return e.ids, true, nil
	}
	ids, over, err := s.app.UserInstallationRepoIDs(ctx, userTok, inst.ID, ghapp.MaxRepositories)
	if err != nil {
		if ghapp.IsStatus(err, http.StatusUnauthorized) || ghapp.IsStatus(err, http.StatusForbidden) {
			return nil, false, fmt.Errorf("%w: list the owner's repositories on %s: %w", vcsapi.ErrReconnect, inst.Account.Login, err)
		}
		return nil, false, fmt.Errorf("ghinstall: list the owner's repositories on %s: %w", inst.Account.Login, err)
	}
	if over {
		return nil, false, fmt.Errorf("%w: %s reaches more than %d repositories in %s",
			vcsapi.ErrTooManyRepositories, ownerID, ghapp.MaxRepositories, inst.Account.Login)
	}
	if ids == nil {
		ids = []int64{}
	}
	s.mu.Lock()
	if (ownerFence{shared: s.ownerGen[ownerID], local: s.localEpoch[ownerID]}) == start {
		s.repos[ck] = repoEntry{ids: ids, fetched: s.now(), fence: start}
	}
	s.mu.Unlock()
	return ids, false, nil
}

// Author is the commit identity: the configured one, else the App's bot account.
func (s *Service) Author(ctx context.Context, token string) vcsapi.CommitAuthor {
	if s == nil {
		return vcsapi.CommitAuthor{}
	}
	s.mu.Lock()
	a := s.author
	s.mu.Unlock()
	if a != nil {
		return *a
	}
	got := vcsapi.CommitAuthor{Name: s.cfg.AuthorName, Email: s.cfg.AuthorEmail}
	if got.Name == "" || got.Email == "" {
		info, err := s.app.Self(ctx)
		if err != nil || info.Slug == "" || token == "" {
			s.log.WarnContext(ctx, "github token: App bot identity unresolved", "error", err)
			return got
		}
		bot := info.Slug + "[bot]"
		u, err := s.app.GetUser(ctx, token, bot)
		if err != nil {
			s.log.WarnContext(ctx, "github token: App bot user unresolved", "login", bot, "error", err)
			return got
		}
		if got.Name == "" {
			got.Name = bot
		}
		if got.Email == "" {
			got.Email = fmt.Sprintf("%d+%s@users.noreply.github.com", u.ID, bot)
		}
	}
	s.mu.Lock()
	s.author = &got
	s.mu.Unlock()
	return got
}

func (s *Service) lockLocal(ctx context.Context, key string) (func(), error) {
	s.mu.Lock()
	if s.keyLocks == nil {
		s.keyLocks = map[string]*keyLock{}
	}
	kl := s.keyLocks[key]
	if kl == nil {
		kl = &keyLock{sem: make(chan struct{}, 1)}
		s.keyLocks[key] = kl
	}
	kl.refs++
	s.mu.Unlock()

	releaseRef := func() {
		s.mu.Lock()
		kl.refs--
		if kl.refs == 0 && s.keyLocks[key] == kl {
			delete(s.keyLocks, key)
		}
		s.mu.Unlock()
	}
	select {
	case kl.sem <- struct{}{}:
		return func() {
			<-kl.sem
			releaseRef()
		}, nil
	case <-ctx.Done():
		releaseRef()
		return nil, ctx.Err()
	}
}

func (s *Service) locked(ctx context.Context, key string, fn func(context.Context) error) error {
	unlock, err := s.lockLocal(ctx, key)
	if err != nil {
		return err
	}
	defer unlock()
	if s.lock == nil {
		return fn(ctx)
	}
	return s.lock(ctx, "ghinstall:"+key, fn)
}

func (s *Service) read(ctx context.Context, key string) (cached, bool, error) {
	if s.vault != nil {
		e, ok, err := s.vault.Get(ctx, vaultKind, key)
		if err != nil || !ok {
			return cached{}, false, err
		}
		var c cached
		if err := json.Unmarshal(e.Data[secretKey], &c); err != nil {
			return cached{}, false, nil
		}
		return c, true, nil
	}
	var sec corev1.Secret
	err := s.k8s.Get(ctx, client.ObjectKey{Namespace: s.namespace, Name: SecretName(key)}, &sec)
	if kerrors.IsNotFound(err) {
		return cached{}, false, nil
	}
	if err != nil {
		return cached{}, false, fmt.Errorf("ghinstall: read %s: %w", SecretName(key), err)
	}
	var c cached
	if err := json.Unmarshal(sec.Data[secretKey], &c); err != nil {
		return cached{}, false, nil
	}
	return c, true, nil
}

func (s *Service) write(ctx context.Context, key string, c cached) error {
	raw, err := json.Marshal(c)
	if err != nil {
		return err
	}
	if s.vault != nil {
		for range 5 {
			cur, ok, err := s.vault.Get(ctx, vaultKind, key)
			if err != nil {
				return fmt.Errorf("ghinstall: read vault %s: %w", key, err)
			}
			ver := ""
			if ok {
				ver = cur.Version
			}
			err = s.vault.Put(ctx, moduleapi.VaultEntry{
				Kind:    vaultKind,
				UserID:  key,
				Data:    map[string][]byte{secretKey: raw},
				Version: ver,
			})
			if errors.Is(err, moduleapi.ErrVaultConflict) {
				continue
			}
			if err != nil {
				return fmt.Errorf("ghinstall: store vault %s: %w", key, err)
			}
			return nil
		}
		return fmt.Errorf("ghinstall: store vault %s: conflict retry limit exceeded", key)
	}
	sec := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: s.namespace, Name: SecretName(key),
		Labels: map[string]string{labelKey: "true"}, Annotations: map[string]string{labelKey + "-key": key}},
		Type: corev1.SecretTypeOpaque, Data: map[string][]byte{secretKey: raw}}
	return s.upsert(ctx, sec)
}

func (s *Service) deleteStored(ctx context.Context, key string) error {
	if s.vault != nil {
		return s.vault.Delete(ctx, vaultKind, key)
	}
	return s.deleteSecret(ctx, s.namespace, SecretName(key))
}

func (s *Service) upsert(ctx context.Context, sec *corev1.Secret) error {
	err := s.k8s.Create(ctx, sec)
	if kerrors.IsAlreadyExists(err) {
		var cur corev1.Secret
		if err := s.k8s.Get(ctx, client.ObjectKeyFromObject(sec), &cur); err != nil {
			return err
		}
		cur.Data = sec.Data
		cur.Labels, cur.Annotations = sec.Labels, sec.Annotations
		if len(sec.OwnerReferences) > 0 {
			cur.OwnerReferences = sec.OwnerReferences
		}
		err = s.k8s.Update(ctx, &cur)
	}
	if err != nil {
		return fmt.Errorf("ghinstall: store %s/%s: %w", sec.Namespace, sec.Name, err)
	}
	return nil
}

func (s *Service) deleteSecret(ctx context.Context, ns, name string) error {
	err := s.k8s.Delete(ctx, &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: name}})
	if kerrors.IsNotFound(err) {
		return nil
	}
	return err
}

// Publish implements vcsapi.WorkloadTokens.
func (s *Service) Publish(
	ctx context.Context, key, ownerID string, opt vcsapi.TokenOptions, target vcsapi.TokenSecret,
) (time.Time, error) {
	if s == nil {
		return time.Time{}, vcsapi.ErrAppOff
	}
	if s.secrets == nil && s.k8s == nil {
		return time.Time{}, vcsapi.ErrUnsupported
	}
	var renewAt time.Time
	err := s.locked(ctx, key, func(ctx context.Context) error {
		entry, start, err := s.forLocked(ctx, key, ownerID, opt, renewBefore)
		if err != nil {
			return err
		}
		if ownerID != "" {
			cur, gerr := s.readOwnerFence(ctx, ownerID)
			if gerr != nil {
				return gerr
			}
			if cur != start || entry.OwnerGen < cur.shared {
				s.cleanupRevokedPublish(context.WithoutCancel(ctx), key, ownerID, entry, "")
				return vcsapi.ErrNotConnected
			}
		}
		set := entry.set(s.Host())
		if err := s.writePublishedSecret(ctx, target, set); err != nil {
			return err
		}
		cur, found, err := s.read(ctx, key)
		if err != nil {
			_ = s.deletePublishedSecret(context.WithoutCancel(ctx), target.Name)
			return err
		}
		if !found || cur.OwnerID != ownerID {
			_ = s.deletePublishedSecret(context.WithoutCancel(ctx), target.Name)
			return vcsapi.ErrNotConnected
		}
		if cur.Published != target.Name {
			cur.Published = target.Name
			if err := s.write(ctx, key, cur); err != nil {
				_ = s.deletePublishedSecret(context.WithoutCancel(ctx), target.Name)
				return err
			}
			s.trackOwnerKey(ctx, ownerID, key)
		}
		entry = cur
		if ownerID != "" {
			curFence, gerr := s.readOwnerFence(ctx, ownerID)
			if gerr != nil || curFence != start || entry.OwnerGen < curFence.shared {
				s.cleanupRevokedPublish(context.WithoutCancel(ctx), key, ownerID, entry, target.Name)
				if gerr != nil {
					return gerr
				}
				return vcsapi.ErrNotConnected
			}
		}
		renewAt = set.ExpiresAt.Add(-renewBefore + 30*time.Second)
		if !entry.RetryAt.IsZero() {
			renewAt = entry.RetryAt
		}
		return nil
	})
	if err != nil {
		return time.Time{}, err
	}
	return renewAt, nil
}

func (s *Service) writePublishedSecret(ctx context.Context, target vcsapi.TokenSecret, set vcsapi.TokenSet) error {
	data := map[string][]byte{
		"token":    []byte(set.Primary),
		"tokens":   []byte(FormatTokens(set.ByNamespace)),
		"expires":  []byte(fmt.Sprint(set.ExpiresAt.Unix())),
		"host":     []byte(s.Host()),
		"username": []byte("x-access-token"),
	}
	if s.secrets != nil {
		return s.secrets.PublishWorkloadSecret(ctx, target.Name, target.Owner, data)
	}
	sec := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: s.sessions, Name: target.Name,
		Labels: map[string]string{labelKey: "true"}}, Type: corev1.SecretTypeOpaque, Data: data}
	if target.Owner != nil {
		sec.OwnerReferences = []metav1.OwnerReference{*target.Owner}
	}
	return s.upsert(ctx, sec)
}

func (s *Service) cleanupRevokedPublish(ctx context.Context, key, ownerID string, entry cached, published string) {
	if published != "" {
		_ = s.deletePublishedSecret(ctx, published)
	}
	if entry.Published != "" && entry.Published != published {
		_ = s.deletePublishedSecret(ctx, entry.Published)
	}
	s.revokeAll(ctx, key, entry, "owner revoked during publish")
	_ = s.deleteStored(ctx, key)
	s.untrackOwnerKey(ctx, ownerID, key)
}

// FormatTokens is the "owner=token …" form github.env and a published Secret carry, sorted by owner.
func FormatTokens(byOwner map[string]string) string {
	parts := make([]string, 0, len(byOwner))
	for _, owner := range slices.Sorted(maps.Keys(byOwner)) {
		parts = append(parts, owner+"="+byOwner[owner])
	}
	return strings.Join(parts, " ")
}

var _ vcsapi.WorkloadTokens = (*Service)(nil)

// Explain is the one stderr line a vessel shows when For failed for ownerID.
func (s *Service) Explain(ctx context.Context, ownerID string, err error) string {
	if s == nil {
		return "GitHub workload token minting is not configured on this gateway"
	}
	if errors.Is(err, vcsapi.ErrTooManyRepositories) {
		return fmt.Sprintf(
			"GitHub token scoping limit exceeded for the session's owner (>%d repositories); "+
				"narrow repository access or contact an admin", ghapp.MaxRepositories,
		)
	}
	connected := false
	if s.user != nil && ownerID != "" {
		_, ok, uerr := s.user(ctx, ownerID)
		connected = ok && uerr == nil
	}
	switch {
	case errors.Is(err, vcsapi.ErrNotConnected), errors.Is(err, ErrNoInstallation) && !connected:
		return "GitHub isn't connected for the session's owner; connect it in Settings → GitHub"
	case errors.Is(err, ErrNoInstallation):
		install := "install the Poseidon GitHub App on the account that owns the repository"
		if info, ierr := s.app.Self(ctx); ierr == nil && info.Slug != "" {
			install += " (https://" + s.Host() + "/apps/" + info.Slug + "/installations/new)"
		}
		return "The Poseidon GitHub App reaches no repository the session's owner can access; " + install
	default:
		return "GitHub credentials are unavailable right now " +
			"(the gateway could not mint a token); git retries on its next call"
	}
}

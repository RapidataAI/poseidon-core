package github

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	git "github.com/go-git/go-git/v5"
	"golang.org/x/sync/singleflight"

	"github.com/RapidataAI/poseidon-core/gateway/modules/github/internal/ghclient"
	"github.com/RapidataAI/poseidon-core/gateway/modules/github/internal/githubapp"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
	"github.com/RapidataAI/poseidon-core/pkg/vcsapi"
)

const (
	credKeyToken      = "github-token"
	credKeyRefresh    = "github-refresh-token"
	credKeyLogin      = "github-login"
	credKeyAccountID  = "github-account-id"
	credKeyExpiresAt  = "github-token-expires-at"
	credKeyAuthSource = "github-auth-source"
	credKeyGeneration = "github-generation"
	credKeyLegacyPAT  = "GITHUB_TOKEN"

	credFanoutTopic   = "github.creds"
	credFanoutRefresh = "refresh"
	credFanoutRevoke  = "revoke"

	personClientTTL  = 5 * time.Minute
	tokenRefreshLead = 5 * time.Minute
)

var allGitHubCredKeys = []string{
	credKeyToken,
	credKeyRefresh,
	credKeyLogin,
	credKeyAccountID,
	credKeyExpiresAt,
	credKeyAuthSource,
	credKeyGeneration,
	credKeyLegacyPAT,
}

var errGenerationMismatch = errors.New("github: credential generation changed during refresh")

// personCredStatus is what GET /api/user/credentials overlays for one person.
type personCredStatus struct {
	HasGitHub bool
	Login     string
	Source    string
}

// IdentityKind is the user_identities kind of a GitHub account, its external id the numeric user id.
const IdentityKind = "github"

type cachedPersonClient struct {
	account   vcsapi.PersonAccount
	cachedAt  time.Time
	expiresAt time.Time
}

// personCreds manages per-person GitHub credentials and a short-lived client cache.
type personCreds struct {
	store           moduleapi.PersonCredentials
	users           moduleapi.Users
	fanout          moduleapi.Fanout
	oauth           *githubapp.Client
	host            string
	apiBaseURL      string
	httpClient      *http.Client
	now             func() time.Time
	log             *slog.Logger
	onAccountChange func(ctx context.Context, userID string)
	onEvict         func(userID string)
	onRefresh       func(userID string)

	mu         sync.Mutex
	clients    map[string]*cachedPersonClient
	evictEpoch map[string]uint64
	sf         singleflight.Group
}

func newPersonCreds(
	store moduleapi.PersonCredentials,
	fanout moduleapi.Fanout,
	oauth *githubapp.Client,
	host, apiBaseURL string,
	log *slog.Logger,
) *personCreds {
	if log == nil {
		log = slog.Default()
	}
	if host == "" {
		host = defaultHost
	}
	if apiBaseURL == "" {
		apiBaseURL = ghclient.DefaultBaseURL
	}
	p := &personCreds{
		store:      store,
		fanout:     fanout,
		oauth:      oauth,
		host:       host,
		apiBaseURL: strings.TrimRight(apiBaseURL, "/"),
		now:        time.Now,
		log:        log,
		clients:    map[string]*cachedPersonClient{},
		evictEpoch: map[string]uint64{},
	}
	if fanout != nil {
		fanout.Subscribe(credFanoutTopic, func(key string, payload []byte) {
			if string(payload) == credFanoutRefresh {
				p.invalidateRefresh(key)
				return
			}
			p.evict(key)
		})
	}
	return p
}

// Status reads the viewer's GitHub connection status for the credentials overlay.
func (p *personCreds) Status(ctx context.Context, userID string) (personCredStatus, error) {
	if p == nil || p.store == nil || userID == "" {
		return personCredStatus{}, nil
	}
	keys, err := p.store.ByUser(ctx, userID)
	if err != nil {
		return personCredStatus{}, err
	}
	rec := parseCredKeys(keys)
	if rec.token == "" {
		return personCredStatus{}, nil
	}
	return personCredStatus{
		HasGitHub: true,
		Login:     rec.login,
		Source:    rec.source,
	}, nil
}

// SaveOAuth atomically replaces all GitHub keys with a fresh generation and invalidates caches.
func (p *personCreds) SaveOAuth(ctx context.Context, userID string, acct githubapp.Account, tok githubapp.Token) error {
	if p == nil || p.store == nil || p.users == nil {
		return errors.New("github: person credential store unavailable")
	}
	login := strings.TrimSpace(acct.Login)
	if login == "" || acct.ID <= 0 || strings.TrimSpace(tok.AccessToken) == "" {
		return errors.New("github: account and access token are required")
	}
	if err := p.users.Link(ctx, userID, moduleapi.Account{
		Kind: IdentityKind, Issuer: p.host, ExternalID: strconv.FormatInt(acct.ID, 10), Label: login,
	}); err != nil {
		return err
	}
	gen := newGenerationID()
	var accountChanged bool
	err := p.store.Mutate(ctx, userID, func(keys map[string][]byte) error {
		prev := parseCredKeys(keys)
		accountChanged = (prev.login != "" && !strings.EqualFold(prev.login, login)) ||
			(prev.token != "" && prev.generation == "")
		clearGitHubKeys(keys)
		keys[credKeyToken] = []byte(tok.AccessToken)
		keys[credKeyLogin] = []byte(login)
		keys[credKeyAccountID] = []byte(strconv.FormatInt(acct.ID, 10))
		keys[credKeyAuthSource] = []byte("oauth")
		keys[credKeyGeneration] = []byte(gen)
		if tok.RefreshToken != "" {
			keys[credKeyRefresh] = []byte(tok.RefreshToken)
		}
		if !tok.ExpiresAt.IsZero() {
			keys[credKeyExpiresAt] = []byte(tok.ExpiresAt.UTC().Format(time.RFC3339))
		}
		return nil
	})
	if err != nil {
		return err
	}
	if accountChanged {
		p.evictAndBroadcast(userID)
		if p.onAccountChange != nil && userID != "" {
			p.onAccountChange(ctx, userID)
		}
		return nil
	}
	p.refreshAndBroadcast(userID)
	return nil
}

// Disconnect removes all GitHub keys (including legacy GITHUB_TOKEN) and invalidates caches.
func (p *personCreds) Disconnect(ctx context.Context, userID string) error {
	if p == nil || p.store == nil || userID == "" {
		return nil
	}
	err := p.store.Mutate(ctx, userID, func(keys map[string][]byte) error {
		clearGitHubKeys(keys)
		return nil
	})
	if errors.Is(err, moduleapi.ErrNoPersonCredentials) {
		err = nil
	}
	if err != nil {
		return err
	}
	p.evictAndBroadcast(userID)
	if p.onAccountChange != nil && userID != "" {
		p.onAccountChange(ctx, userID)
	}
	return nil
}

// CoAuthor is userID's connected GitHub account as a commit trailer names it, the noreply address
// that links the commit to their account; ok is false without a connection made since ids were kept.
func (p *personCreds) CoAuthor(ctx context.Context, userID string) (login, email string, ok bool) {
	if p == nil || p.store == nil || userID == "" {
		return "", "", false
	}
	keys, err := p.store.ByUser(ctx, userID)
	if err != nil {
		return "", "", false
	}
	rec := parseCredKeys(keys)
	if rec.login == "" || rec.accountID == "" {
		return "", "", false
	}
	return rec.login, rec.accountID + "+" + rec.login + "@users.noreply." + p.host, true
}

// UserToken implements ghinstall.UserToken over per-person credentials.
func (p *personCreds) UserToken(ctx context.Context, userID string) (string, bool, error) {
	cred, ok, err := p.CredentialForUser(ctx, userID)
	if err != nil || !ok {
		return "", false, err
	}
	return cred.Token, true, nil
}

// CredentialForUser returns a valid credential for userID, refreshing OAuth tokens safely.
func (p *personCreds) CredentialForUser(ctx context.Context, userID string) (moduleapi.PRCredential, bool, error) {
	cred, _, ok, err := p.resolveCredential(ctx, userID)
	return cred, ok, err
}

type resolvedCred struct {
	cred      moduleapi.PRCredential
	expiresAt time.Time
	ok        bool
}

func (p *personCreds) resolveCredential(
	ctx context.Context, userID string,
) (moduleapi.PRCredential, time.Time, bool, error) {
	if p == nil || p.store == nil {
		return moduleapi.PRCredential{}, time.Time{}, false, nil
	}
	norm := strings.TrimSpace(userID)
	if norm == "" {
		return moduleapi.PRCredential{}, time.Time{}, false, nil
	}
	ch := p.sf.DoChan(norm, func() (any, error) {
		sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
		defer cancel()
		cred, exp, ok, err := p.resolveCredentialOnce(sctx, norm)
		return resolvedCred{cred: cred, expiresAt: exp, ok: ok}, err
	})
	select {
	case <-ctx.Done():
		return moduleapi.PRCredential{}, time.Time{}, false, ctx.Err()
	case res := <-ch:
		if res.Err != nil {
			return moduleapi.PRCredential{}, time.Time{}, false, res.Err
		}
		rc := res.Val.(resolvedCred)
		return rc.cred, rc.expiresAt, rc.ok, nil
	}
}

func (p *personCreds) resolveCredentialOnce(
	ctx context.Context, norm string,
) (moduleapi.PRCredential, time.Time, bool, error) {
	keys, err := p.store.ByUser(ctx, norm)
	if err != nil {
		return moduleapi.PRCredential{}, time.Time{}, false, err
	}
	rec := parseCredKeys(keys)
	if rec.token == "" {
		return moduleapi.PRCredential{}, time.Time{}, false, nil
	}
	now := p.now()
	if rec.expiresAt.IsZero() || now.Add(tokenRefreshLead).Before(rec.expiresAt) {
		return moduleapi.PRCredential{Token: rec.token, Login: rec.login}, rec.expiresAt, true, nil
	}
	if rec.refresh == "" || p.oauth == nil {
		if !now.Before(rec.expiresAt) {
			return moduleapi.PRCredential{}, time.Time{}, false, vcsapi.ErrReconnect
		}
		return moduleapi.PRCredential{Token: rec.token, Login: rec.login}, rec.expiresAt, true, nil
	}
	return p.refreshCredential(ctx, norm, rec)
}

func (p *personCreds) refreshCredential(
	ctx context.Context, userID string, rec credRecord,
) (moduleapi.PRCredential, time.Time, bool, error) {
	expectedGen := rec.generation
	expectedRefresh := rec.refresh
	refreshed, rerr := p.oauth.Refresh(ctx, expectedRefresh)
	if rerr != nil {
		if latest, ok, lerr := p.rereadAfterRace(ctx, userID, expectedGen, expectedRefresh); lerr == nil && ok {
			return latest.cred, latest.expiresAt, true, nil
		} else if lerr == nil && !ok && latest.disconnected {
			p.evict(userID)
			return moduleapi.PRCredential{}, time.Time{}, false, nil
		}
		if errors.Is(rerr, githubapp.ErrRejected) {
			return moduleapi.PRCredential{}, time.Time{}, false, fmt.Errorf("%w: %v", vcsapi.ErrReconnect, rerr)
		}
		if p.now().Before(rec.expiresAt) {
			p.log.WarnContext(ctx, "github creds: refresh failed; serving unexpired token", "user_id", userID, "error", rerr)
			return moduleapi.PRCredential{Token: rec.token, Login: rec.login}, rec.expiresAt, true, nil
		}
		return moduleapi.PRCredential{}, time.Time{}, false, rerr
	}

	err := p.store.Mutate(ctx, userID, func(cur map[string][]byte) error {
		curRec := parseCredKeys(cur)
		if curRec.token == "" || curRec.generation != expectedGen || curRec.refresh != expectedRefresh {
			return errGenerationMismatch
		}
		cur[credKeyToken] = []byte(refreshed.AccessToken)
		if refreshed.RefreshToken != "" {
			cur[credKeyRefresh] = []byte(refreshed.RefreshToken)
		}
		if !refreshed.ExpiresAt.IsZero() {
			cur[credKeyExpiresAt] = []byte(refreshed.ExpiresAt.UTC().Format(time.RFC3339))
		} else {
			delete(cur, credKeyExpiresAt)
		}
		return nil
	})
	if errors.Is(err, moduleapi.ErrNoPersonCredentials) {
		p.evict(userID)
		return moduleapi.PRCredential{}, time.Time{}, false, nil
	}
	if errors.Is(err, errGenerationMismatch) {
		keys, rErr := p.store.ByUser(ctx, userID)
		if rErr != nil {
			p.evict(userID)
			return moduleapi.PRCredential{}, time.Time{}, false, rErr
		}
		latest := parseCredKeys(keys)
		if latest.token == "" {
			p.evict(userID)
			return moduleapi.PRCredential{}, time.Time{}, false, nil
		}
		p.dropCachedClient(userID)
		if !latest.expiresAt.IsZero() && !p.now().Before(latest.expiresAt) {
			return moduleapi.PRCredential{}, time.Time{}, false, vcsapi.ErrReconnect
		}
		return moduleapi.PRCredential{Token: latest.token, Login: latest.login}, latest.expiresAt, true, nil
	}
	if err != nil {
		return moduleapi.PRCredential{}, time.Time{}, false, err
	}
	p.dropCachedClient(userID)
	if p.onRefresh != nil {
		p.onRefresh(strings.TrimSpace(userID))
	}
	if p.fanout != nil {
		p.fanout.Publish(credFanoutTopic, userID, []byte(credFanoutRefresh))
	}
	return moduleapi.PRCredential{Token: refreshed.AccessToken, Login: rec.login}, refreshed.ExpiresAt, true, nil
}

type raceResult struct {
	cred         moduleapi.PRCredential
	expiresAt    time.Time
	disconnected bool
}

func (p *personCreds) rereadAfterRace(
	ctx context.Context, userID, expectedGen, expectedRefresh string,
) (raceResult, bool, error) {
	keys, err := p.store.ByUser(ctx, userID)
	if err != nil {
		return raceResult{}, false, err
	}
	latest := parseCredKeys(keys)
	if latest.token == "" {
		return raceResult{disconnected: true}, false, nil
	}
	if latest.generation != expectedGen || latest.refresh != expectedRefresh {
		if latest.expiresAt.IsZero() || p.now().Before(latest.expiresAt) {
			return raceResult{
				cred:      moduleapi.PRCredential{Token: latest.token, Login: latest.login},
				expiresAt: latest.expiresAt,
			}, true, nil
		}
	}
	return raceResult{}, false, nil
}

// Account implements vcsapi.PersonVCS with a 5-minute TTL cache, singleflight, and drop-on-401.
func (p *personCreds) Account(ctx context.Context, userID string) (vcsapi.PersonAccount, error) {
	if p == nil || p.store == nil {
		return vcsapi.PersonAccount{}, vcsapi.ErrNotConnected
	}
	norm := strings.TrimSpace(userID)
	if norm == "" {
		return vcsapi.PersonAccount{}, vcsapi.ErrNotConnected
	}
	if acct, ok := p.cachedAccount(norm); ok {
		return acct, nil
	}
	for range 2 {
		startEpoch := p.epoch(norm)
		cred, expiresAt, ok, err := p.resolveCredential(ctx, norm)
		if err != nil {
			return vcsapi.PersonAccount{}, err
		}
		if !ok || cred.Token == "" {
			return vcsapi.PersonAccount{}, vcsapi.ErrNotConnected
		}
		acct := p.buildAccount(norm, cred)
		if p.keep(norm, startEpoch, acct, expiresAt) {
			return acct, nil
		}
	}
	keys, err := p.store.ByUser(ctx, norm)
	if err != nil {
		return vcsapi.PersonAccount{}, err
	}
	latest := parseCredKeys(keys)
	if latest.token == "" {
		return vcsapi.PersonAccount{}, vcsapi.ErrNotConnected
	}
	if !latest.expiresAt.IsZero() && !p.now().Before(latest.expiresAt) {
		return vcsapi.PersonAccount{}, vcsapi.ErrReconnect
	}
	return p.buildAccount(norm, moduleapi.PRCredential{Token: latest.token, Login: latest.login}), nil
}

func (p *personCreds) buildAccount(norm string, cred moduleapi.PRCredential) vcsapi.PersonAccount {
	cl := ghclient.New(cred.Token, p.apiBaseURL, p.httpClient)
	cl.SetHost(p.host)
	return vcsapi.PersonAccount{
		Client: &personClientAdapter{
			cl:    cl,
			on401: func() { p.evict(norm) },
		},
		Login: cred.Login,
	}
}

func (p *personCreds) dropCachedClient(norm string) {
	p.mu.Lock()
	delete(p.clients, norm)
	p.mu.Unlock()
}

func (p *personCreds) epoch(norm string) uint64 {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.evictEpoch[norm]
}

func (p *personCreds) keep(norm string, startEpoch uint64, acct vcsapi.PersonAccount, expiresAt time.Time) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.evictEpoch[norm] != startEpoch {
		return false
	}
	p.clients[norm] = &cachedPersonClient{account: acct, cachedAt: p.now(), expiresAt: expiresAt}
	return true
}

func (p *personCreds) cachedAccount(norm string) (vcsapi.PersonAccount, bool) {
	now := p.now()
	p.mu.Lock()
	defer p.mu.Unlock()
	e, ok := p.clients[norm]
	if !ok {
		return vcsapi.PersonAccount{}, false
	}
	if now.Sub(e.cachedAt) >= personClientTTL {
		delete(p.clients, norm)
		return vcsapi.PersonAccount{}, false
	}
	if !e.expiresAt.IsZero() && !now.Add(tokenRefreshLead).Before(e.expiresAt) {
		delete(p.clients, norm)
		return vcsapi.PersonAccount{}, false
	}
	return e.account, true
}

func (p *personCreds) invalidateRefresh(userID string) {
	norm := strings.TrimSpace(userID)
	if norm == "" {
		return
	}
	p.mu.Lock()
	p.evictEpoch[norm]++
	delete(p.clients, norm)
	p.mu.Unlock()
	p.sf.Forget(norm)
	if p.onRefresh != nil {
		p.onRefresh(norm)
	}
}

func (p *personCreds) refreshAndBroadcast(userID string) {
	norm := strings.TrimSpace(userID)
	if norm == "" {
		return
	}
	p.mu.Lock()
	p.evictEpoch[norm]++
	delete(p.clients, norm)
	p.mu.Unlock()
	p.sf.Forget(norm)
	if p.onRefresh != nil {
		p.onRefresh(norm)
	}
	if p.fanout != nil {
		p.fanout.Publish(credFanoutTopic, norm, []byte(credFanoutRefresh))
	}
}

func (p *personCreds) evict(userID string) {
	norm := strings.TrimSpace(userID)
	if norm == "" {
		return
	}
	p.mu.Lock()
	p.evictEpoch[norm]++
	delete(p.clients, norm)
	p.mu.Unlock()
	p.sf.Forget(norm)
	if p.onEvict != nil {
		p.onEvict(norm)
	}
}

func (p *personCreds) evictAndBroadcast(userID string) {
	norm := strings.TrimSpace(userID)
	if norm == "" {
		return
	}
	p.evict(norm)
	if p.fanout != nil {
		p.fanout.Publish(credFanoutTopic, norm, []byte(credFanoutRevoke))
	}
}

type credRecord struct {
	token      string
	refresh    string
	login      string
	accountID  string
	source     string
	generation string
	expiresAt  time.Time
}

func parseCredKeys(keys map[string][]byte) credRecord {
	var r credRecord
	r.token = strings.TrimSpace(string(keys[credKeyToken]))
	legacy := false
	if r.token == "" {
		if pat := strings.TrimSpace(string(keys[credKeyLegacyPAT])); pat != "" {
			r.token = pat
			legacy = true
		}
	}
	r.refresh = strings.TrimSpace(string(keys[credKeyRefresh]))
	r.login = strings.TrimSpace(string(keys[credKeyLogin]))
	r.accountID = strings.TrimSpace(string(keys[credKeyAccountID]))
	r.source = strings.TrimSpace(string(keys[credKeyAuthSource]))
	r.generation = strings.TrimSpace(string(keys[credKeyGeneration]))
	if raw := strings.TrimSpace(string(keys[credKeyExpiresAt])); raw != "" {
		if t, err := time.Parse(time.RFC3339, raw); err == nil {
			r.expiresAt = t
		}
	}
	if r.source == "" && r.token != "" {
		if r.refresh != "" && !legacy {
			r.source = "oauth"
		} else {
			r.source = "pat"
		}
	}
	return r
}

func clearGitHubKeys(keys map[string][]byte) {
	for _, k := range allGitHubCredKeys {
		delete(keys, k)
	}
}

func newGenerationID() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

// resolveGitHubAccount calls GET /user to resolve the authenticated GitHub account.
func resolveGitHubAccount(
	ctx context.Context, apiBaseURL string, hc *http.Client, accessToken string,
) (githubapp.Account, error) {
	if strings.TrimSpace(accessToken) == "" {
		return githubapp.Account{}, errors.New("github: empty access token")
	}
	if apiBaseURL == "" {
		apiBaseURL = ghclient.DefaultBaseURL
	}
	if hc == nil {
		hc = &http.Client{Timeout: 15 * time.Second}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(apiBaseURL, "/")+"/user", nil)
	if err != nil {
		return githubapp.Account{}, err
	}
	req.Header.Set("Authorization", "Bearer "+accessToken)
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	resp, err := hc.Do(req)
	if err != nil {
		return githubapp.Account{}, err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode != http.StatusOK {
		return githubapp.Account{}, fmt.Errorf("github: GET /user -> %d: %s", resp.StatusCode, strings.TrimSpace(string(raw)))
	}
	var u struct {
		ID    int64  `json:"id"`
		Login string `json:"login"`
	}
	if err := json.Unmarshal(raw, &u); err != nil {
		return githubapp.Account{}, err
	}
	return githubapp.Account{ID: u.ID, Login: strings.TrimSpace(u.Login)}, nil
}

// personClientAdapter adapts *ghclient.Client to vcsapi.PersonClient and drops cache on 401.
type personClientAdapter struct {
	vcsapi.UnimplementedPersonClient
	cl    *ghclient.Client
	on401 func()
}

var (
	_ vcsapi.PersonClient = (*personClientAdapter)(nil)
	_ vcsapi.GitSync      = (*personClientAdapter)(nil)
)

func (a *personClientAdapter) wrap(err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, ghclient.ErrUnauthorized) && a.on401 != nil {
		a.on401()
	}
	return translateGHClientError(err)
}

func (a *personClientAdapter) CreatePullRequest(
	ctx context.Context, repo string, pr vcsapi.NewPullRequest,
) (vcsapi.CreatedPullRequest, error) {
	got, err := a.cl.CreatePullRequest(ctx, repo, ghclient.NewPullRequest{
		Title: pr.Title, Body: pr.Body, Head: pr.Head, Base: pr.Base, Draft: pr.Draft,
	})
	if err != nil {
		return vcsapi.CreatedPullRequest{}, a.wrap(err)
	}
	return vcsapi.CreatedPullRequest{Number: got.Number, URL: got.URL, Draft: got.Draft}, nil
}

func (a *personClientAdapter) UpdatePullRequest(
	ctx context.Context, repo string, number int, edit vcsapi.PullRequestEdit,
) error {
	if err := edit.ValidateState(); err != nil {
		return err
	}
	var state *string
	if edit.State != nil {
		s := string(*edit.State)
		state = &s
	}
	if edit.Title != nil || edit.Body != nil || state != nil || len(edit.AddLabels) == 0 {
		gh := ghclient.PullRequestEdit{Title: edit.Title, Body: edit.Body, State: state}
		if err := a.cl.UpdatePullRequest(ctx, repo, number, gh); err != nil {
			return a.wrap(err)
		}
	}
	if len(edit.AddLabels) == 0 {
		return nil
	}
	return a.wrap(a.cl.AddLabels(ctx, repo, number, edit.AddLabels))
}

func (a *personClientAdapter) FindOpenPullRequest(
	ctx context.Context, repo, branch string,
) (vcsapi.CreatedPullRequest, error) {
	got, err := a.cl.FindOpenPullRequest(ctx, repo, branch)
	if err != nil {
		return vcsapi.CreatedPullRequest{}, a.wrap(err)
	}
	return vcsapi.CreatedPullRequest{Number: got.Number, URL: got.URL, Draft: got.Draft}, nil
}

func (a *personClientAdapter) MarkPullRequestReadyForReview(ctx context.Context, repo string, number int) error {
	return a.wrap(a.cl.MarkPullRequestReadyForReview(ctx, repo, number))
}

func (a *personClientAdapter) MergeState(ctx context.Context, repo string, number int) (vcsapi.MergeState, error) {
	got, err := a.cl.MergeState(ctx, repo, number)
	if err != nil {
		return vcsapi.MergeState{}, a.wrap(err)
	}
	out := vcsapi.MergeState{
		HeadSHA: got.HeadSHA, State: got.State, Draft: got.Draft, Status: got.Status,
		ReviewDecision: got.ReviewDecision, Permission: got.Permission, CanBypass: got.CanBypass,
		CanAutoMerge: got.CanAutoMerge, CanCancelAuto: got.CanCancelAuto,
		DefaultMethod: got.DefaultMethod, Author: got.Author, Approved: got.Approved,
	}
	if got.AutoMerge != nil {
		out.AutoMerge = &vcsapi.AutoMerge{EnabledBy: got.AutoMerge.EnabledBy, Method: got.AutoMerge.Method}
	}
	for _, r := range got.LatestReviews {
		out.LatestReviews = append(out.LatestReviews, vcsapi.LatestReview{Author: r.Author, State: r.State, Commit: r.Commit})
	}
	return out, nil
}

func (a *personClientAdapter) MergePullRequest(
	ctx context.Context, repo string, number int, method, headSHA string,
) error {
	return a.wrap(a.cl.MergePullRequest(ctx, repo, number, method, headSHA))
}

func (a *personClientAdapter) EnableAutoMerge(
	ctx context.Context, repo string, number int, method, headSHA string,
) error {
	return a.wrap(a.cl.EnableAutoMerge(ctx, repo, number, method, headSHA))
}

func (a *personClientAdapter) DisableAutoMerge(ctx context.Context, repo string, number int) error {
	return a.wrap(a.cl.DisableAutoMerge(ctx, repo, number))
}

func (a *personClientAdapter) ApprovePullRequest(ctx context.Context, repo string, number int, headSHA string) error {
	return a.wrap(a.cl.ApprovePullRequest(ctx, repo, number, headSHA))
}

func (a *personClientAdapter) RemoveReviewRequest(ctx context.Context, repo string, number int, login string) error {
	return a.wrap(a.cl.RemoveReviewRequest(ctx, repo, number, login))
}

func (a *personClientAdapter) ViewedFiles(
	ctx context.Context, repo string, number int,
) (vcsapi.PullRequestViewed, error) {
	got, err := a.cl.ViewedFiles(ctx, repo, number)
	if err != nil {
		return vcsapi.PullRequestViewed{}, a.wrap(err)
	}
	files := make([]vcsapi.ViewedFile, len(got.Files))
	for i, f := range got.Files {
		files[i] = vcsapi.ViewedFile{Path: f.Path, State: vcsapi.FileViewedState(f.State)}
	}
	return vcsapi.PullRequestViewed{HeadSHA: got.HeadSHA, Files: files, Truncated: got.Truncated}, nil
}

func (a *personClientAdapter) SetFilesViewed(
	ctx context.Context, repo string, number int, changes []vcsapi.ViewedChange,
) error {
	in := make([]ghclient.ViewedChange, len(changes))
	for i, ch := range changes {
		in[i] = ghclient.ViewedChange{Path: ch.Path, Viewed: ch.Viewed}
	}
	return a.wrap(a.cl.SetFilesViewed(ctx, repo, number, in))
}

func (a *personClientAdapter) CommitFiles(ctx context.Context, repo string, fc vcsapi.FileCommit) (string, error) {
	sha, err := a.cl.CommitFiles(ctx, repo, ghclient.FileCommit{
		Base: fc.Base, Branch: fc.Branch, Message: fc.Message, Files: fc.Files, Deletes: fc.Deletes,
	})
	return sha, a.wrap(err)
}

func (a *personClientAdapter) FetchRepository(ctx context.Context, r *git.Repository, repo, branch, into string) error {
	return a.wrap(a.cl.FetchRepository(ctx, r, repo, branch, into))
}

func (a *personClientAdapter) PushRepository(ctx context.Context, r *git.Repository, repo, from, branch string) error {
	return a.wrap(a.cl.PushRepository(ctx, r, repo, from, branch))
}

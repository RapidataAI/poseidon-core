package github

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"hash/fnv"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/RapidataAI/poseidon-core/gateway/modules/github/internal/ghclient"
	"github.com/RapidataAI/poseidon-core/gateway/modules/github/internal/ghinstall"
	"github.com/RapidataAI/poseidon-core/gateway/modules/github/internal/githubapp"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi/moduletest"
	"github.com/RapidataAI/poseidon-core/pkg/vcsapi"
)

// legacyAwareKeys is an in-memory PersonCredentials keyed by users.id that also allows seeding the
// legacy GITHUB_TOKEN key.
type legacyAwareKeys struct {
	mu     sync.Mutex
	people map[string]map[string][]byte
}

func newLegacyAwareKeys() *legacyAwareKeys {
	return &legacyAwareKeys{people: map[string]map[string][]byte{}}
}

func (l *legacyAwareKeys) seed(userID string, data map[string][]byte) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.people[userID] = maps.Clone(data)
}

func (l *legacyAwareKeys) ByUser(_ context.Context, userID string) (map[string][]byte, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if d := l.people[userID]; d != nil {
		return maps.Clone(d), nil
	}
	return map[string][]byte{}, nil
}

func (l *legacyAwareKeys) BySecret(context.Context, string) (string, map[string][]byte, bool, error) {
	return "", nil, false, nil
}

func (l *legacyAwareKeys) Mutate(_ context.Context, userID string, fn func(map[string][]byte) error) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	cp := maps.Clone(l.people[userID])
	if cp == nil {
		cp = map[string][]byte{}
	}
	if err := fn(cp); err != nil {
		return err
	}
	if len(cp) == 0 {
		delete(l.people, userID)
		return nil
	}
	l.people[userID] = cp
	return nil
}

// testAccount is the GitHub account userID connects as: one numeric id per person, any login.
func testAccount(userID, login string) githubapp.Account {
	h := fnv.New32a()
	_, _ = h.Write([]byte(userID))
	return githubapp.Account{ID: int64(h.Sum32()) + 1, Login: login}
}

func testOAuthClient(t *testing.T, fn http.HandlerFunc) *githubapp.Client {
	t.Helper()
	srv := httptest.NewServer(fn)
	t.Cleanup(srv.Close)
	return githubapp.NewClient(githubapp.Config{
		ClientID:     "Iv23li-test",
		ClientSecret: "secret",
		RedirectURL:  "https://poseidon.example/auth/github/callback",
		TokenURL:     srv.URL + "/access_token",
		APIBaseURL:   srv.URL,
	}, srv.Client())
}

// S4: an in-flight OAuth refresh must never resurrect an account after Disconnect.
func TestConcurrentRefreshVsDisconnectDoesNotResurrect(t *testing.T) {
	ctx := context.Background()
	store := moduletest.NewPersonKeys("github-")
	refreshStarted := make(chan struct{})
	releaseRefresh := make(chan struct{})

	oauth := testOAuthClient(t, func(w http.ResponseWriter, _ *http.Request) {
		close(refreshStarted)
		<-releaseRefresh
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"access_token":"ghu_resurrected","refresh_token":"ghr_new","expires_in":28800}`))
	})
	pc := newPersonCreds(store, nil, oauth, "github.com", "", nil)
	pc.users = &moduletest.MemUsers{}
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	pc.now = func() time.Time { return now }

	if err := pc.SaveOAuth(ctx, "alice@example.com", testAccount("alice@example.com", "alice"), githubapp.Token{
		AccessToken:  "ghu_old",
		RefreshToken: "ghr_old",
		ExpiresAt:    now.Add(2 * time.Minute),
	}); err != nil {
		t.Fatal(err)
	}

	var wg sync.WaitGroup
	var cred moduleapi.PRCredential
	var ok bool
	var credErr error
	wg.Go(func() {
		cred, ok, credErr = pc.CredentialForUser(ctx, "alice@example.com")
	})

	<-refreshStarted
	if err := pc.Disconnect(ctx, "alice@example.com"); err != nil {
		t.Fatal(err)
	}
	close(releaseRefresh)
	wg.Wait()

	if credErr != nil || ok || cred.Token != "" {
		t.Fatalf("refresh after disconnect returned (%+v, ok=%v, err=%v); want disconnected", cred, ok, credErr)
	}
	keys, err := store.ByUser(ctx, "alice@example.com")
	if err != nil || len(keys) != 0 {
		t.Fatalf("store keys after disconnect = %v (%v); want empty (no resurrection)", keys, err)
	}
}

// S4 + S5: an in-flight OAuth refresh for account A must not overwrite a concurrent reconnect to account B.
func TestConcurrentRefreshVsReconnectDoesNotOverwriteNewAccount(t *testing.T) {
	ctx := context.Background()
	store := moduletest.NewPersonKeys("github-")
	refreshStarted := make(chan struct{})
	releaseRefresh := make(chan struct{})

	oauth := testOAuthClient(t, func(w http.ResponseWriter, _ *http.Request) {
		close(refreshStarted)
		<-releaseRefresh
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"access_token":"ghu_stale_a","refresh_token":"ghr_stale_a","expires_in":28800}`))
	})
	pc := newPersonCreds(store, nil, oauth, "github.com", "", nil)
	pc.users = &moduletest.MemUsers{}
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	pc.now = func() time.Time { return now }

	if err := pc.SaveOAuth(ctx, "alice@example.com", testAccount("alice@example.com", "alice-old"), githubapp.Token{
		AccessToken:  "ghu_a",
		RefreshToken: "ghr_a",
		ExpiresAt:    now.Add(2 * time.Minute),
	}); err != nil {
		t.Fatal(err)
	}

	var wg sync.WaitGroup
	var cred moduleapi.PRCredential
	var ok bool
	var credErr error
	wg.Go(func() {
		cred, ok, credErr = pc.CredentialForUser(ctx, "alice@example.com")
	})

	<-refreshStarted
	// Reconnect to account B without a refresh token (verifies stale refresh token is also cleared).
	if err := pc.SaveOAuth(ctx, "alice@example.com", testAccount("alice@example.com", "alice-new"), githubapp.Token{
		AccessToken: "ghu_b",
		ExpiresAt:   now.Add(8 * time.Hour),
	}); err != nil {
		t.Fatal(err)
	}
	close(releaseRefresh)
	wg.Wait()

	if credErr != nil || !ok || cred.Token != "ghu_b" || cred.Login != "alice-new" {
		t.Fatalf("refresh raced with reconnect returned (%+v, ok=%v, err=%v); want ghu_b / alice-new", cred, ok, credErr)
	}
	keys, _ := store.ByUser(ctx, "alice@example.com")
	if string(keys[credKeyToken]) != "ghu_b" || string(keys[credKeyLogin]) != "alice-new" || len(keys[credKeyRefresh]) != 0 {
		t.Fatalf("stored keys = %v; stale account A data survived", keys)
	}
}

// S4: Disconnect or SaveOAuth on replica A immediately evicts the cached client on replica B via Fanout.
func TestCrossReplicaFanoutInvalidatesCachedClient(t *testing.T) {
	ctx := context.Background()
	store := moduletest.NewPersonKeys("github-")
	fanA, fanB := moduletest.LinkedFanouts()

	var seenTokens []string
	var tokMu sync.Mutex
	ghSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tokMu.Lock()
		seenTokens = append(seenTokens, r.Header.Get("Authorization"))
		tokMu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`[]`))
	}))
	t.Cleanup(ghSrv.Close)

	repA := newPersonCreds(store, fanA, nil, "github.com", ghSrv.URL, nil)

	repA.users = &moduletest.MemUsers{}
	repB := newPersonCreds(store, fanB, nil, "github.com", ghSrv.URL, nil)
	repA.httpClient = ghSrv.Client()
	repB.httpClient = ghSrv.Client()

	if err := repA.SaveOAuth(ctx, "alice@example.com", testAccount("alice@example.com", "alice"), githubapp.Token{
		AccessToken: "ghu_v1",
		ExpiresAt:   time.Now().Add(time.Hour),
	}); err != nil {
		t.Fatal(err)
	}

	// Warm replica B's client cache.
	acct1, err := repB.Account(ctx, "alice@example.com")
	if err != nil || acct1.Login != "alice" {
		t.Fatalf("repB.Account = %+v, %v", acct1, err)
	}
	if _, err := acct1.Client.FindOpenPullRequest(ctx, "o/r", "feat/x"); err != nil {
		t.Fatal(err)
	}

	// Disconnect on replica A -> replica B must immediately reject Account as not connected.
	if err := repA.Disconnect(ctx, "alice@example.com"); err != nil {
		t.Fatal(err)
	}
	if _, err := repB.Account(ctx, "alice@example.com"); !errors.Is(err, vcsapi.ErrNotConnected) {
		t.Fatalf("repB.Account after repA.Disconnect = %v; want ErrNotConnected", err)
	}

	// Reconnect on replica A with a new token -> replica B serves the new token.
	if err := repA.SaveOAuth(ctx, "alice@example.com", testAccount("alice@example.com", "alice2"), githubapp.Token{
		AccessToken: "ghu_v2",
		ExpiresAt:   time.Now().Add(time.Hour),
	}); err != nil {
		t.Fatal(err)
	}
	acct2, err := repB.Account(ctx, "alice@example.com")
	if err != nil || acct2.Login != "alice2" {
		t.Fatalf("repB.Account after reconnect = %+v, %v", acct2, err)
	}
	if _, err := acct2.Client.FindOpenPullRequest(ctx, "o/r", "feat/x"); err != nil {
		t.Fatal(err)
	}
	tokMu.Lock()
	defer tokMu.Unlock()
	if len(seenTokens) != 2 || seenTokens[0] != "Bearer ghu_v1" || seenTokens[1] != "Bearer ghu_v2" {
		t.Fatalf("tokens sent = %v; want [Bearer ghu_v1, Bearer ghu_v2]", seenTokens)
	}
}

func TestLegacyGitHubTokenReadAndCleanup(t *testing.T) {
	ctx := context.Background()
	store := newLegacyAwareKeys()
	store.seed("alice@example.com", map[string][]byte{
		credKeyLegacyPAT: []byte("ghp_legacy123"),
	})
	pc := newPersonCreds(store, nil, nil, "github.com", "", nil)
	pc.users = &moduletest.MemUsers{}

	cred, ok, err := pc.CredentialForUser(ctx, "alice@example.com")
	if err != nil || !ok || cred.Token != "ghp_legacy123" {
		t.Fatalf("legacy read = (%+v, %v, %v); want ghp_legacy123", cred, ok, err)
	}
	st, err := pc.Status(ctx, "alice@example.com")
	if err != nil || !st.HasGitHub || st.Source != "pat" {
		t.Fatalf("legacy status = %+v, %v; want hasGitHub/pat", st, err)
	}

	// SaveOAuth must delete legacy GITHUB_TOKEN.
	if err := pc.SaveOAuth(ctx, "alice@example.com", testAccount("alice@example.com", "alice"), githubapp.Token{
		AccessToken: "ghu_new",
		ExpiresAt:   time.Now().Add(time.Hour),
	}); err != nil {
		t.Fatal(err)
	}
	keys, _ := store.ByUser(ctx, "alice@example.com")
	if _, hasLegacy := keys[credKeyLegacyPAT]; hasLegacy {
		t.Fatalf("legacy GITHUB_TOKEN survived SaveOAuth: %v", keys)
	}
	if string(keys[credKeyToken]) != "ghu_new" || string(keys[credKeyLogin]) != "alice" {
		t.Fatalf("keys after SaveOAuth = %v", keys)
	}

	// Disconnect clears everything including legacy key if present.
	store.seed("alice@example.com", map[string][]byte{
		credKeyLegacyPAT: []byte("ghp_legacy123"),
		credKeyToken:     []byte("ghu_new"),
	})
	if err := pc.Disconnect(ctx, "alice@example.com"); err != nil {
		t.Fatal(err)
	}
	keys, _ = store.ByUser(ctx, "alice@example.com")
	if len(keys) != 0 {
		t.Fatalf("keys after Disconnect = %v; want empty", keys)
	}
}

func TestPersonClientDropsCacheOn401(t *testing.T) {
	ctx := context.Background()
	store := moduletest.NewPersonKeys("github-")
	var calls atomic.Int32
	ghSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := calls.Add(1)
		if strings.Contains(r.Header.Get("Authorization"), "ghu_bad") {
			http.Error(w, `{"message":"Bad credentials"}`, http.StatusUnauthorized)
			return
		}
		if n < 2 {
			t.Errorf("unexpected auth on call %d: %s", n, r.Header.Get("Authorization"))
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`[]`))
	}))
	t.Cleanup(ghSrv.Close)

	pc := newPersonCreds(store, nil, nil, "github.com", ghSrv.URL, nil)

	pc.users = &moduletest.MemUsers{}
	pc.httpClient = ghSrv.Client()
	if err := pc.SaveOAuth(ctx, "alice@example.com", testAccount("alice@example.com", "alice"), githubapp.Token{
		AccessToken: "ghu_bad",
		ExpiresAt:   time.Now().Add(time.Hour),
	}); err != nil {
		t.Fatal(err)
	}

	acct, err := pc.Account(ctx, "alice@example.com")
	if err != nil {
		t.Fatal(err)
	}
	_, err = acct.Client.FindOpenPullRequest(ctx, "o/r", "feat/x")
	if !errors.Is(err, vcsapi.ErrUnauthorized) {
		t.Fatalf("err = %v; want vcsapi.ErrUnauthorized", err)
	}
	// Cache entry was evicted on 401.
	pc.mu.Lock()
	_, stillCached := pc.clients["alice@example.com"]
	pc.mu.Unlock()
	if stillCached {
		t.Fatal("401 did not evict cached person client")
	}
}

type hookPersonKeys struct {
	moduleapi.PersonCredentials
	onByUser func(ctx context.Context, email string) (map[string][]byte, error)
	onMutate func(ctx context.Context, email string, fn func(map[string][]byte) error) error
}

func (h *hookPersonKeys) ByUser(ctx context.Context, email string) (map[string][]byte, error) {
	if h.onByUser != nil {
		return h.onByUser(ctx, email)
	}
	return h.PersonCredentials.ByUser(ctx, email)
}

func (h *hookPersonKeys) Mutate(ctx context.Context, email string, fn func(map[string][]byte) error) error {
	if h.onMutate != nil {
		return h.onMutate(ctx, email, fn)
	}
	return h.PersonCredentials.Mutate(ctx, email, fn)
}

// An in-flight Account() racing with Disconnect must not repopulate the cache.
func TestInFlightAccountVsDisconnectDoesNotRepopulateCache(t *testing.T) {
	ctx := context.Background()
	base := moduletest.NewPersonKeys("github-")
	readEntered := make(chan struct{})
	releaseRead := make(chan struct{})
	var firstRead atomic.Bool
	store := &hookPersonKeys{
		PersonCredentials: base,
		onByUser: func(ctx context.Context, email string) (map[string][]byte, error) {
			keys, err := base.ByUser(ctx, email)
			if firstRead.CompareAndSwap(false, true) {
				close(readEntered)
				<-releaseRead
			}
			return keys, err
		},
	}

	var disconnectedEmail string
	pc := newPersonCreds(store, nil, nil, "github.com", "", nil)
	pc.users = &moduletest.MemUsers{}
	pc.onAccountChange = func(_ context.Context, email string) { disconnectedEmail = email }

	if err := pc.SaveOAuth(ctx, "alice@example.com", testAccount("alice@example.com", "alice"), githubapp.Token{
		AccessToken: "ghu_live",
		ExpiresAt:   time.Now().Add(time.Hour),
	}); err != nil {
		t.Fatal(err)
	}

	var wg sync.WaitGroup
	var acctErr error
	wg.Go(func() {
		_, acctErr = pc.Account(ctx, "alice@example.com")
	})

	<-readEntered
	if err := pc.Disconnect(ctx, "alice@example.com"); err != nil {
		t.Fatal(err)
	}
	close(releaseRead)
	wg.Wait()

	if !errors.Is(acctErr, vcsapi.ErrNotConnected) {
		t.Fatalf("Account err = %v, want vcsapi.ErrNotConnected", acctErr)
	}
	if disconnectedEmail != "alice@example.com" {
		t.Fatalf("onDisconnect email = %q, want alice@example.com", disconnectedEmail)
	}
	pc.mu.Lock()
	_, cached := pc.clients["alice@example.com"]
	pc.mu.Unlock()
	if cached {
		t.Fatal("stale client was cached after Disconnect")
	}
	if _, err := pc.Account(ctx, "alice@example.com"); !errors.Is(err, vcsapi.ErrNotConnected) {
		t.Fatalf("subsequent Account = %v, want vcsapi.ErrNotConnected", err)
	}
}

// Concurrent UserToken and Account refreshes coalesce into a single OAuth refresh call.
func TestConcurrentUserTokenRefreshesShareSingleflight(t *testing.T) {
	ctx := context.Background()
	store := moduletest.NewPersonKeys("github-")
	var refreshes atomic.Int32
	refreshEntered := make(chan struct{})
	releaseRefresh := make(chan struct{})

	oauth := testOAuthClient(t, func(w http.ResponseWriter, _ *http.Request) {
		if refreshes.Add(1) == 1 {
			close(refreshEntered)
			<-releaseRefresh
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"access_token":"ghu_fresh","refresh_token":"ghr_next","expires_in":28800}`))
	})
	pc := newPersonCreds(store, nil, oauth, "github.com", "", nil)
	pc.users = &moduletest.MemUsers{}
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	pc.now = func() time.Time { return now }

	if err := pc.SaveOAuth(ctx, "alice@example.com", testAccount("alice@example.com", "alice"), githubapp.Token{
		AccessToken:  "ghu_expiring",
		RefreshToken: "ghr_once",
		ExpiresAt:    now.Add(2 * time.Minute),
	}); err != nil {
		t.Fatal(err)
	}

	const n = 8
	var wg sync.WaitGroup
	errs := make(chan error, n)
	toks := make(chan string, n)
	for i := range n {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			if i%2 == 0 {
				tok, ok, err := pc.UserToken(ctx, "alice@example.com")
				if err != nil || !ok {
					errs <- errors.New("UserToken failed")
					return
				}
				toks <- tok
				return
			}
			acct, err := pc.Account(ctx, "alice@example.com")
			if err != nil || acct.Login != "alice" {
				errs <- errors.New("Account failed")
				return
			}
			toks <- "ghu_fresh"
		}(i)
	}
	<-refreshEntered
	time.Sleep(30 * time.Millisecond)
	close(releaseRefresh)
	wg.Wait()
	close(errs)
	close(toks)

	for err := range errs {
		t.Fatal(err)
	}
	for tok := range toks {
		if tok != "ghu_fresh" {
			t.Fatalf("got token %q, want ghu_fresh", tok)
		}
	}
	if got := refreshes.Load(); got != 1 {
		t.Fatalf("OAuth refresh calls = %d, want 1", got)
	}
}

// A refresh whose Mutate finds no credential Secret treats the account as disconnected.
func TestRefreshWithNoPersonCredentialsReturnsDisconnected(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	base := moduletest.NewPersonKeys("github-")
	var gone atomic.Bool
	store := &hookPersonKeys{
		PersonCredentials: base,
		onMutate: func(ctx context.Context, userID string, fn func(map[string][]byte) error) error {
			if gone.Load() {
				return moduleapi.ErrNoPersonCredentials
			}
			return base.Mutate(ctx, userID, fn)
		},
	}
	oauth := testOAuthClient(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"access_token":"ghu_unpersisted","refresh_token":"ghr_new","expires_in":28800}`))
	})
	pc := newPersonCreds(store, nil, oauth, "github.com", "", nil)
	pc.users = &moduletest.MemUsers{}
	pc.now = func() time.Time { return now }

	if err := pc.SaveOAuth(ctx, "alice@example.com", testAccount("alice@example.com", "alice"), githubapp.Token{
		AccessToken:  "ghu_expiring",
		RefreshToken: "ghr_old",
		ExpiresAt:    now.Add(2 * time.Minute),
	}); err != nil {
		t.Fatal(err)
	}
	gone.Store(true)

	if _, err := pc.Account(ctx, "alice@example.com"); !errors.Is(err, vcsapi.ErrNotConnected) {
		t.Fatalf("Account = %v, want vcsapi.ErrNotConnected", err)
	}
	cred, ok, err := pc.CredentialForUser(ctx, "alice@example.com")
	if err != nil || ok || cred.Token != "" {
		t.Fatalf("CredentialForUser = (%+v, ok=%v, err=%v), want disconnected", cred, ok, err)
	}
}

// Same-account reconnect refreshes cache without revoking workload tokens; account switch or legacy upgrade revokes.
func TestSaveOAuthRevokesOnlyOnAccountChangeOrLegacyUpgrade(t *testing.T) {
	ctx := context.Background()
	store := newLegacyAwareKeys()
	var accountChanges, evicts, refreshes []string
	pc := newPersonCreds(store, nil, nil, "github.com", "", nil)
	pc.users = &moduletest.MemUsers{}
	pc.onAccountChange = func(_ context.Context, email string) { accountChanges = append(accountChanges, email) }
	pc.onEvict = func(email string) { evicts = append(evicts, email) }
	pc.onRefresh = func(email string) { refreshes = append(refreshes, email) }

	// Initial connect does not revoke live workload tokens or bump ownerGen.
	if err := pc.SaveOAuth(ctx, "alice@example.com", testAccount("alice@example.com", "alice"), githubapp.Token{
		AccessToken: "ghu_1", ExpiresAt: time.Now().Add(time.Hour),
	}); err != nil {
		t.Fatal(err)
	}
	if len(accountChanges) != 0 || len(evicts) != 0 || len(refreshes) != 1 {
		t.Fatalf("initial connect: accountChanges=%v evicts=%v refreshes=%v", accountChanges, evicts, refreshes)
	}

	// Same-account reconnect (case-insensitive) refreshes cache without bumping ownerGen or revoking tokens.
	if err := pc.SaveOAuth(ctx, "alice@example.com", testAccount("alice@example.com", "Alice"), githubapp.Token{
		AccessToken: "ghu_2", ExpiresAt: time.Now().Add(time.Hour),
	}); err != nil {
		t.Fatal(err)
	}
	if len(accountChanges) != 0 || len(evicts) != 0 || len(refreshes) != 2 {
		t.Fatalf("same-account reconnect: accountChanges=%v evicts=%v refreshes=%v", accountChanges, evicts, refreshes)
	}

	// Switching GitHub accounts MUST evict and revoke workload tokens.
	if err := pc.SaveOAuth(ctx, "alice@example.com", testAccount("alice@example.com", "alice-alt"), githubapp.Token{
		AccessToken: "ghu_3", ExpiresAt: time.Now().Add(time.Hour),
	}); err != nil {
		t.Fatal(err)
	}
	if len(accountChanges) != 1 || accountChanges[0] != "alice@example.com" || len(evicts) != 1 {
		t.Fatalf("account switch: accountChanges=%v evicts=%v, want alice@example.com", accountChanges, evicts)
	}

	// Upgrading from a legacy PAT without github-generation MUST evict and revoke workload tokens.
	store.seed("bob@example.com", map[string][]byte{credKeyLegacyPAT: []byte("ghp_old")})
	if err := pc.SaveOAuth(ctx, "bob@example.com", testAccount("bob@example.com", "bob"), githubapp.Token{
		AccessToken: "ghu_bob", ExpiresAt: time.Now().Add(time.Hour),
	}); err != nil {
		t.Fatal(err)
	}
	if len(accountChanges) != 2 || accountChanges[1] != "bob@example.com" || len(evicts) != 2 {
		t.Fatalf("legacy upgrade: accountChanges=%v evicts=%v, want bob@example.com revoked", accountChanges, evicts)
	}
}

// Normal OAuth refresh caches on pass 1, and concurrent 401 eviction on the expiring token
// does not falsely return ErrNotConnected.
func TestAccountOAuthRefreshWithConcurrent401EvictionSucceeds(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)

	t.Run("normal refresh caches on first pass without extra read", func(t *testing.T) {
		base := moduletest.NewPersonKeys("github-")
		var reads atomic.Int32
		store := &hookPersonKeys{
			PersonCredentials: base,
			onByUser: func(ctx context.Context, email string) (map[string][]byte, error) {
				reads.Add(1)
				return base.ByUser(ctx, email)
			},
		}
		oauth := testOAuthClient(t, func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"access_token":"ghu_fresh","refresh_token":"ghr_new","expires_in":28800}`))
		})
		pc := newPersonCreds(store, nil, oauth, "github.com", "", nil)
		pc.users = &moduletest.MemUsers{}
		pc.now = func() time.Time { return now }
		if err := pc.SaveOAuth(ctx, "alice@example.com", testAccount("alice@example.com", "alice"), githubapp.Token{
			AccessToken: "ghu_expiring", RefreshToken: "ghr_old", ExpiresAt: now.Add(2 * time.Minute),
		}); err != nil {
			t.Fatal(err)
		}
		acct, err := pc.Account(ctx, "alice@example.com")
		if err != nil || acct.Login != "alice" {
			t.Fatalf("Account = %+v, %v", acct, err)
		}
		if got := reads.Load(); got != 1 {
			t.Fatalf("ByEmail reads = %d, want 1", got)
		}
	})

	t.Run("concurrent 401 evictions during refresh do not return ErrNotConnected", func(t *testing.T) {
		base := moduletest.NewPersonKeys("github-")
		var pc *personCreds
		var byEmailCalls atomic.Int32
		store := &hookPersonKeys{
			PersonCredentials: base,
			onByUser: func(ctx context.Context, email string) (map[string][]byte, error) {
				n := byEmailCalls.Add(1)
				keys, err := base.ByUser(ctx, email)
				// Simulate concurrent 401 evictions on the old expiring token during passes 1 and 2.
				if n <= 2 && pc != nil {
					pc.evict(email)
				}
				return keys, err
			},
		}
		var sawAuth string
		ghSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			sawAuth = r.Header.Get("Authorization")
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`[]`))
		}))
		t.Cleanup(ghSrv.Close)
		oauth := testOAuthClient(t, func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"access_token":"ghu_fresh","refresh_token":"ghr_new","expires_in":28800}`))
		})
		pc = newPersonCreds(store, nil, oauth, "github.com", ghSrv.URL, nil)
		pc.users = &moduletest.MemUsers{}
		pc.httpClient = ghSrv.Client()
		pc.now = func() time.Time { return now }
		if err := pc.SaveOAuth(ctx, "alice@example.com", testAccount("alice@example.com", "alice"), githubapp.Token{
			AccessToken: "ghu_expiring", RefreshToken: "ghr_old", ExpiresAt: now.Add(2 * time.Minute),
		}); err != nil {
			t.Fatal(err)
		}

		acct, err := pc.Account(ctx, "alice@example.com")
		if err != nil || acct.Login != "alice" {
			t.Fatalf("Account = %+v, %v; want fresh client despite concurrent 401 evictions", acct, err)
		}
		if _, err := acct.Client.FindOpenPullRequest(ctx, "o/r", "feat/x"); err != nil {
			t.Fatalf("FindOpenPullRequest: %v", err)
		}
		if sawAuth != "Bearer ghu_fresh" {
			t.Fatalf("Authorization = %q, want Bearer ghu_fresh", sawAuth)
		}
	})
}

// OAuth refresh fanout on replica A drops replica B's person/repo caches without aborting an in-flight mint.
func TestCrossReplicaOAuthRefreshDoesNotAbortInFlightMint(t *testing.T) {
	ctx := context.Background()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	pemKey := pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)})

	store := moduletest.NewPersonKeys("github-")
	vault := &moduletest.Vault{}
	fanA, fanB := moduletest.LinkedFanouts()

	var mu sync.Mutex
	var mintEntered, releaseMint chan struct{}
	var seenPRAuth []string
	var revoked []string
	seq := 0

	ghSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/repos/o/r/pulls":
			mu.Lock()
			seenPRAuth = append(seenPRAuth, r.Header.Get("Authorization"))
			mu.Unlock()
			_, _ = w.Write([]byte(`[]`))
		case r.Method == http.MethodGet && r.URL.Path == "/user/installations":
			_ = json.NewEncoder(w).Encode(map[string]any{"installations": []map[string]any{
				{"id": 1, "account": map[string]any{"login": "example-org"}},
			}})
		case r.Method == http.MethodGet && r.URL.Path == "/user/installations/1/repositories":
			_ = json.NewEncoder(w).Encode(map[string]any{"repositories": []map[string]any{{"id": 101}}})
		case r.Method == http.MethodPost && r.URL.Path == "/app/installations/1/access_tokens":
			mu.Lock()
			entered, release := mintEntered, releaseMint
			mu.Unlock()
			if entered != nil {
				close(entered)
				<-release
			}
			mu.Lock()
			seq++
			tok := fmt.Sprintf("ghs_fan_%d", seq)
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{
				"token":      tok,
				"expires_at": time.Now().Add(time.Hour).UTC().Format(time.RFC3339),
			})
		case r.Method == http.MethodDelete && r.URL.Path == "/installation/token":
			mu.Lock()
			revoked = append(revoked, strings.TrimPrefix(r.Header.Get("Authorization"), "token "))
			mu.Unlock()
			w.WriteHeader(http.StatusNoContent)
		default:
			http.Error(w, "unexpected "+r.Method+" "+r.URL.Path, http.StatusNotFound)
		}
	}))
	t.Cleanup(ghSrv.Close)

	oauth := testOAuthClient(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"access_token":"ghu_refreshed","refresh_token":"ghr_next","expires_in":28800}`))
	})

	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	repA := newPersonCreds(store, fanA, oauth, "github.com", ghSrv.URL, nil)
	repA.users = &moduletest.MemUsers{}
	repB := newPersonCreds(store, fanB, oauth, "github.com", ghSrv.URL, nil)
	repA.httpClient = ghSrv.Client()
	repB.httpClient = ghSrv.Client()
	// Replica A sees the token as near-expiry; replica B sees it as fresh so B starts minting without refreshing.
	repA.now = func() time.Time { return now.Add(56 * time.Minute) }
	repB.now = func() time.Time { return now }

	instCfg := ghinstall.Config{
		AppID: "5", PrivateKey: pemKey, Permissions: ghinstall.DefaultPermissions, RepoScope: ghinstall.RepoScopeUser,
		AllowOrgFallback: false, Org: "example-org", BaseURL: ghSrv.URL,
	}
	instA, err := ghinstall.NewWithVault(instCfg, vault, repA.UserToken, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	instB, err := ghinstall.NewWithVault(instCfg, vault, repB.UserToken, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	repA.onAccountChange = func(ctx context.Context, email string) { _ = instA.RevokeOwner(ctx, email) }
	repA.onEvict = instA.EvictOwnerCache
	repA.onRefresh = instA.ClearRepoCache
	repB.onAccountChange = func(ctx context.Context, email string) { _ = instB.RevokeOwner(ctx, email) }
	repB.onEvict = instB.EvictOwnerCache
	repB.onRefresh = instB.ClearRepoCache

	if err := repA.SaveOAuth(ctx, "alice@example.com", testAccount("alice@example.com", "alice"), githubapp.Token{
		AccessToken:  "ghu_initial",
		RefreshToken: "ghr_initial",
		ExpiresAt:    now.Add(time.Hour),
	}); err != nil {
		t.Fatal(err)
	}

	// Warm replica B's person client cache.
	acct1, err := repB.Account(ctx, "alice@example.com")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := acct1.Client.FindOpenPullRequest(ctx, "o/r", "feat/x"); err != nil {
		t.Fatal(err)
	}

	// Start an in-flight ghinstall.For mint on replica B and run an OAuth refresh on replica A.
	mu.Lock()
	mintEntered = make(chan struct{})
	releaseMint = make(chan struct{})
	entered1, release1 := mintEntered, releaseMint
	mu.Unlock()

	var wg sync.WaitGroup
	var gotSet vcsapi.TokenSet
	var gotErr error
	wg.Go(func() {
		gotSet, gotErr = instB.For(ctx, "ves-refresh", "alice@example.com", vcsapi.TokenOptions{})
	})

	<-entered1
	cred, ok, err := repA.CredentialForUser(ctx, "alice@example.com")
	if err != nil || !ok || cred.Token != "ghu_refreshed" {
		t.Fatalf("repA refresh = (%+v, ok=%v, err=%v), want ghu_refreshed", cred, ok, err)
	}
	close(release1)
	wg.Wait()

	if gotErr != nil || gotSet.Primary != "ghs_fan_1" {
		t.Fatalf("instB.For during peer OAuth refresh = (%+v, %v), want ghs_fan_1", gotSet, gotErr)
	}
	mu.Lock()
	gotRevoked := slices.Clone(revoked)
	mu.Unlock()
	if len(gotRevoked) != 0 {
		t.Fatalf("revoked after OAuth refresh = %v, want none", gotRevoked)
	}

	// Refresh fanout still invalidated replica B's cached person client so it picks up ghu_refreshed.
	acct2, err := repB.Account(ctx, "alice@example.com")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := acct2.Client.FindOpenPullRequest(ctx, "o/r", "feat/x"); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	gotAuth := slices.Clone(seenPRAuth)
	mu.Unlock()
	if !slices.Equal(gotAuth, []string{"Bearer ghu_initial", "Bearer ghu_refreshed"}) {
		t.Fatalf("PR auth headers = %v, want [Bearer ghu_initial, Bearer ghu_refreshed]", gotAuth)
	}

	// In contrast, Disconnect on replica A sends "revoke" and aborts an in-flight mint on replica B.
	mu.Lock()
	mintEntered = make(chan struct{})
	releaseMint = make(chan struct{})
	entered2, release2 := mintEntered, releaseMint
	mu.Unlock()

	wg.Go(func() {
		gotSet, gotErr = instB.For(ctx, "ves-disconnect", "alice@example.com", vcsapi.TokenOptions{})
	})

	<-entered2
	if err := repA.Disconnect(ctx, "alice@example.com"); err != nil {
		t.Fatalf("repA.Disconnect: %v", err)
	}
	close(release2)
	wg.Wait()

	if !errors.Is(gotErr, vcsapi.ErrNotConnected) || gotSet.Primary != "" {
		t.Fatalf("instB.For during peer Disconnect = (%+v, %v), want vcsapi.ErrNotConnected", gotSet, gotErr)
	}
	mu.Lock()
	gotRevoked = slices.Clone(revoked)
	mu.Unlock()
	if !slices.Contains(gotRevoked, "ghs_fan_2") {
		t.Fatalf("revoked after Disconnect = %v, want ghs_fan_2 revoked", gotRevoked)
	}
}

// UpdatePullRequest forwards a state of open or closed to GitHub and refuses any other.
func TestPersonClientUpdatePullRequest(t *testing.T) {
	var got string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		raw, _ := json.Marshal(body)
		got = r.Method + " " + r.URL.Path + " " + string(raw)
		w.Write([]byte(`{}`))
	}))
	defer srv.Close()
	a := &personClientAdapter{cl: ghclient.New("user-pat", srv.URL, nil)}
	state := func(s vcsapi.PullRequestState) *vcsapi.PullRequestState { return &s }
	title := "t"
	for _, tc := range []struct {
		name    string
		edit    vcsapi.PullRequestEdit
		want    string
		wantErr bool
	}{
		{"close", vcsapi.PullRequestEdit{State: state(vcsapi.PullRequestClosed)}, `PATCH /repos/o/r/pulls/7 {"state":"closed"}`, false},
		{"reopen with title", vcsapi.PullRequestEdit{Title: &title, State: state(vcsapi.PullRequestOpen)}, `PATCH /repos/o/r/pulls/7 {"state":"open","title":"t"}`, false},
		{"merged", vcsapi.PullRequestEdit{State: state("merged")}, "", true},
		{"nothing", vcsapi.PullRequestEdit{}, "", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got = ""
			err := a.UpdatePullRequest(context.Background(), "o/r", 7, tc.edit)
			if (err != nil) != tc.wantErr || got != tc.want {
				t.Fatalf("UpdatePullRequest = %v, request %q; want error %v, request %q", err, got, tc.wantErr, tc.want)
			}
		})
	}
}

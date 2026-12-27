package auth

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"golang.org/x/oauth2"
)

const (
	// rotationGrace keeps the pre-rotation token working for requests already in flight.
	rotationGrace = time.Minute
	// sessionCacheTTL is how long another replica keeps honouring a session that was just ended.
	sessionCacheTTL = 10 * time.Second
	revalidateTick  = time.Minute
	revalidateBatch = 200
	refreshTimeout  = 15 * time.Second
	// refreshBackoffMax caps the wait between re-checks of a session whose IdP keeps failing to answer.
	refreshBackoffMax = 30 * time.Minute
)

var errUnreadableRefreshToken = errors.New("session refresh token unreadable")

// Session is one signed-in browser. Current is false when it was found by its previous token.
type Session struct {
	ID          int64
	User        User
	Current     bool
	ExpiresAt   time.Time
	ValidatedAt time.Time
	RotatedAt   time.Time
}

// DueSession is a session waiting to be re-checked with the IdP.
type DueSession struct {
	ID     int64
	Email  string
	UserID string
}

// SessionStore keeps sessions keyed by the SHA-256 of their cookie token.
type SessionStore interface {
	Create(ctx context.Context, tokenHash []byte, u User, refreshToken string, expiresAt time.Time) error
	// Get finds a session by its current token, or by its previous one if rotated after prevValidSince.
	// It does not judge expiry.
	Get(ctx context.Context, tokenHash []byte, prevValidSince time.Time) (s Session, found bool, err error)
	// GetByID finds the session a host cookie names. It does not judge expiry.
	GetByID(ctx context.Context, id int64) (s Session, found bool, err error)
	// SpendTicket records a host ticket's nonce until expiresAt and reports whether this was its first use.
	SpendTicket(ctx context.Context, nonce string, expiresAt time.Time) (bool, error)
	// Rotate swaps current for next if the session was last rotated at or before dueBefore.
	Rotate(ctx context.Context, id int64, current, next []byte, dueBefore time.Time) (bool, error)
	Delete(ctx context.Context, id int64) error
	ListDue(ctx context.Context, before, activeSince time.Time, skipIDs []int64, limit int) ([]DueSession, error)
	// Refresh hands redeem the stored sealed token of a session still due, under a lock only one replica holds, and
	// stores what it returns. False: another replica holds the lock, or the session is no longer due.
	Refresh(ctx context.Context, id int64, dueBefore time.Time, redeem func(sealed string) (string, error)) (bool, error)
	// DeleteEnded removes expired sessions, idle sessions, and those past RevalidateGrace.
	DeleteEnded(ctx context.Context, inactiveBefore, graceBefore time.Time) (int64, error)
}

// SetSessionStore wires where sessions live. Without one nobody can sign in.
func (h *Handler) SetSessionStore(s SessionStore) { h.sessions = s }

type cachedSession struct {
	s  Session
	at time.Time
}

// refreshRetry is when a session whose IdP failed to answer is next re-checked.
type refreshRetry struct {
	failures int
	at       time.Time
}

type sessionCache struct {
	m      sync.Map // string(tokenHash) -> cachedSession
	stores atomic.Uint64
}

func (h *Handler) clock() time.Time {
	if h.now != nil {
		return h.now()
	}
	return time.Now()
}

func (h *Handler) sessionConfig() SessionConfig {
	if h.config.Session.CookieName == "" {
		return DefaultSessionConfig
	}
	return h.config.Session
}

func (h *Handler) refreshKey() []byte { return h.DerivedKey("session refresh token") }

// hashSessionToken is the stored form of a session token; changing its domain tag ends every session.
func hashSessionToken(token string) []byte {
	sum := sha256.Sum256([]byte("host-only:" + token))
	return sum[:]
}

func newSessionToken() (string, error) {
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return "", fmt.Errorf("generating session token: %w", err)
	}
	return base64.RawURLEncoding.EncodeToString(raw), nil
}

// startSession records a session for user and hands the browser its cookie.
func (h *Handler) startSession(ctx context.Context, w http.ResponseWriter, user *User, refreshToken string) error {
	if h.sessions == nil {
		return errors.New("no session store configured")
	}
	token, err := newSessionToken()
	if err != nil {
		return err
	}
	cfg := h.sessionConfig()
	now := h.clock()
	expires := now.Add(cfg.MaxLifetime)
	sealed := ""
	if h.local == nil && refreshToken == "" {
		expires = now.Add(min(cfg.MaxLifetime, cfg.RevalidateGrace))
		slog.WarnContext(ctx, "no IdP refresh token; session cannot be re-checked and ends at the revalidation grace",
			"email", user.Email, "lifetime", expires.Sub(now))
	} else if refreshToken != "" {
		if sealed, err = encrypt(h.refreshKey(), sealedRefresh{Token: refreshToken, Scopes: h.oauth2Config.Scopes}); err != nil {
			return fmt.Errorf("sealing refresh token: %w", err)
		}
	}
	if err := h.sessions.Create(ctx, hashSessionToken(token), *user, sealed, expires); err != nil {
		return fmt.Errorf("storing session: %w", err)
	}
	h.setSessionCookie(w, token, expires.Sub(now))
	return nil
}

func (h *Handler) setSessionCookie(w http.ResponseWriter, value string, lifetime time.Duration) {
	cfg := h.sessionConfig()
	maxAge := int(lifetime.Seconds())
	if value == "" || maxAge <= 0 {
		maxAge = -1
	}
	http.SetCookie(w, &http.Cookie{
		Name:     h.cookieName(scriptProofPrefix, cfg.CookieName),
		Value:    value,
		Path:     "/",
		MaxAge:   maxAge,
		HttpOnly: true,
		Secure:   !h.config.InsecureCookie,
		SameSite: cfg.SameSite,
	})
}

const (
	// hostPrefix keeps a cookie on the one host that set it and stops any other host from setting
	// one by that name.
	hostPrefix = "__Host-"
	// scriptProofPrefix is hostPrefix that a page's script cannot set either (document.cookie);
	// browsers that predate it still apply hostPrefix's rules.
	scriptProofPrefix = "__Host-Http-"
)

// cookieName is base behind prefix; plain HTTP cannot carry either prefix.
func (h *Handler) cookieName(prefix, base string) string {
	if h.config.InsecureCookie {
		return base
	}
	return prefix + base
}

// lookup finds the live session r's cookie names. A store error refuses the request, and so do
// two cookies of that name.
func (h *Handler) lookup(r *http.Request) (s Session, tokenHash []byte, ok bool) {
	if h.sessions == nil {
		return Session{}, nil, false
	}
	tokenHash, ok = h.cookieTokenHash(r)
	if !ok {
		return Session{}, nil, false
	}
	key := string(tokenHash)
	now := h.clock()

	if e, hit := h.cache.m.Load(key); hit && now.Sub(e.(cachedSession).at) < sessionCacheTTL {
		s = e.(cachedSession).s
	} else {
		got, found, err := h.sessions.Get(r.Context(), tokenHash, now.Add(-rotationGrace))
		if err != nil {
			slog.ErrorContext(r.Context(), "session lookup failed", "error", err)
			return Session{}, nil, false
		}
		if !found {
			h.cache.m.Delete(key)
			return Session{}, nil, false
		}
		s = got
		h.remember(key, s, now)
	}
	if !h.live(s, now) {
		return Session{}, nil, false
	}
	return s, tokenHash, true
}

// cookieTokenHash hashes the one session cookie r carries; ok is false with none or several.
func (h *Handler) cookieTokenHash(r *http.Request) ([]byte, bool) {
	cookies := r.CookiesNamed(h.cookieName(scriptProofPrefix, h.sessionConfig().CookieName))
	if len(cookies) != 1 || cookies[0].Value == "" {
		return nil, false
	}
	return hashSessionToken(cookies[0].Value), true
}

// StreamToken is how a long-lived stream finds its cookie's session in a query of its own: the
// token's hash, and the earliest rotation after which a previous token still counts.
type StreamToken struct {
	Hash           []byte
	PrevValidSince time.Time
}

// StreamToken reads r's session cookie as lookup does; ok is false without exactly one, or
// without a session store.
func (h *Handler) StreamToken(r *http.Request) (StreamToken, bool) {
	if h.sessions == nil {
		return StreamToken{}, false
	}
	hash, ok := h.cookieTokenHash(r)
	if !ok {
		return StreamToken{}, false
	}
	return StreamToken{Hash: hash, PrevValidSince: h.clock().Add(-rotationGrace)}, true
}

// Live reports whether s, read fresh from the session store, still authenticates a request.
func (h *Handler) Live(s Session) bool { return h.live(s, h.clock()) }

// sessionByID finds the live session a host cookie names, cached like lookup.
func (h *Handler) sessionByID(ctx context.Context, id int64) (Session, bool) {
	if h.sessions == nil {
		return Session{}, false
	}
	key := sessionIDKey(id)
	now := h.clock()
	var s Session
	if e, hit := h.cache.m.Load(key); hit && now.Sub(e.(cachedSession).at) < sessionCacheTTL {
		s = e.(cachedSession).s
	} else {
		got, found, err := h.sessions.GetByID(ctx, id)
		if err != nil {
			slog.ErrorContext(ctx, "session lookup by id failed", "error", err)
			return Session{}, false
		}
		if !found {
			h.cache.m.Delete(key)
			return Session{}, false
		}
		s = got
		h.remember(key, s, now)
	}
	return s, h.live(s, now)
}

func sessionIDKey(id int64) string { return fmt.Sprintf("id:%d", id) }

// live reports whether s may still sign a request in at now.
func (h *Handler) live(s Session, now time.Time) bool {
	cfg := h.sessionConfig()
	switch {
	case !now.Before(s.ExpiresAt),
		h.local == nil && now.Sub(s.ValidatedAt) > cfg.RevalidateGrace,
		now.Sub(s.RotatedAt) > cfg.MaxInactiveLifetime,
		!s.Current && now.Sub(s.RotatedAt) > rotationGrace:
		return false
	}
	return true
}

// sessionUser is the person whose live session r carries, without touching the session.
func (h *Handler) sessionUser(r *http.Request) (*User, bool) {
	s, _, ok := h.lookup(r)
	if !ok {
		return nil, false
	}
	u := s.User
	return &u, true
}

// activeSessionUser is sessionUser for a dashboard request: it counts as activity, and
// replaces the cookie's token once RotationInterval has passed since the last replacement.
func (h *Handler) activeSessionUser(w http.ResponseWriter, r *http.Request) (*User, bool) {
	s, tokenHash, ok := h.lookup(r)
	if !ok {
		return nil, false
	}
	u := s.User
	cfg := h.sessionConfig()
	now := h.clock()
	if !s.Current || now.Sub(s.RotatedAt) < cfg.RotationInterval {
		return &u, true
	}
	next, err := newSessionToken()
	if err != nil {
		slog.ErrorContext(r.Context(), "session rotation: token generation failed", "error", err)
		return &u, true
	}
	rotated, err := h.sessions.Rotate(r.Context(), s.ID, tokenHash, hashSessionToken(next), now.Add(-cfg.RotationInterval))
	if err != nil {
		slog.ErrorContext(r.Context(), "session rotation failed", "error", err)
		return &u, true
	}
	if rotated {
		h.cache.m.Delete(string(tokenHash))
		h.setSessionCookie(w, next, s.ExpiresAt.Sub(now))
	}
	return &u, true
}

func (h *Handler) remember(key string, s Session, now time.Time) {
	h.cache.m.Store(key, cachedSession{s: s, at: now})
	if h.cache.stores.Add(1)%256 != 0 {
		return
	}
	h.cache.m.Range(func(k, v any) bool {
		if now.Sub(v.(cachedSession).at) >= sessionCacheTTL {
			h.cache.m.Delete(k)
		}
		return true
	})
}

// endSession deletes the session r carries and clears its cookie.
func (h *Handler) endSession(w http.ResponseWriter, r *http.Request) {
	if s, tokenHash, ok := h.lookup(r); ok {
		h.cache.m.Delete(string(tokenHash))
		h.cache.m.Delete(sessionIDKey(s.ID))
		if err := h.sessions.Delete(r.Context(), s.ID); err != nil {
			slog.ErrorContext(r.Context(), "deleting session at logout failed", "error", err)
		}
	}
	h.setSessionCookie(w, "", 0)
}

// RunRevalidation re-checks every session with the IdP until ctx ends. Run it on the leader; the
// per-session lock in Refresh covers a lease handover, when two leaders briefly overlap.
func (h *Handler) RunRevalidation(ctx context.Context) {
	t := time.NewTicker(revalidateTick)
	defer t.Stop()
	for {
		h.revalidateDue(ctx)
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

func (h *Handler) revalidateDue(ctx context.Context) {
	if h.sessions == nil {
		return
	}
	cfg := h.sessionConfig()
	now := h.clock()
	inactiveBefore := now.Add(-cfg.MaxInactiveLifetime)
	if n, err := h.sessions.DeleteEnded(ctx, inactiveBefore, time.Time{}); err != nil {
		slog.WarnContext(ctx, "deleting ended sessions failed", "error", err)
	} else if n > 0 {
		slog.InfoContext(ctx, "deleted ended sessions", "count", n)
	}
	if h.local != nil {
		return
	}
	retries := make(map[int64]refreshRetry, len(h.refreshRetries))
	skipIDs := make([]int64, 0, len(h.refreshRetries))
	for id, r := range h.refreshRetries {
		if now.Before(r.at) {
			retries[id] = r
			skipIDs = append(skipIDs, id)
		}
	}
	dueBefore := now.Add(-cfg.RevalidateInterval)
	due, err := h.sessions.ListDue(ctx, dueBefore, inactiveBefore, skipIDs, revalidateBatch)
	if err != nil {
		slog.WarnContext(ctx, "listing sessions to re-check failed", "error", err)
		return
	}
	anyBusy := false
	for _, d := range due {
		if ctx.Err() != nil {
			return
		}
		r := h.refreshRetries[d.ID]
		retry, busy := h.revalidate(ctx, d, dueBefore)
		if busy {
			anyBusy = true
		}
		if retry {
			r.failures++
			r.at = now.Add(min(revalidateTick<<min(r.failures-1, 5), refreshBackoffMax))
			retries[d.ID] = r
		}
	}
	h.refreshRetries = retries
	// Prune past-grace rows only after refreshing healthy ones, draining the backlog, and when no handover lock is held.
	if ctx.Err() == nil && len(due) < revalidateBatch && !anyBusy {
		if n, err := h.sessions.DeleteEnded(ctx, inactiveBefore, now.Add(-cfg.RevalidateGrace)); err != nil {
			slog.WarnContext(ctx, "deleting past-grace sessions failed", "error", err)
		} else if n > 0 {
			slog.InfoContext(ctx, "deleted past-grace sessions", "count", n)
		}
	}
}

// revalidate redeems the session's refresh token and reports whether to retry later or whether
// another replica currently holds the session's refresh lock.
func (h *Handler) revalidate(ctx context.Context, d DueSession, dueBefore time.Time) (retry, busy bool) {
	// Detached from the lease: a redeemed token the IdP has rotated must still be stored.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*refreshTimeout)
	defer cancel()
	var fresh *oauth2.Token
	var signedIn []string
	claimed, err := h.sessions.Refresh(ctx, d.ID, dueBefore, func(sealed string) (string, error) {
		s, err := h.unsealRefresh(sealed)
		if err != nil {
			return "", fmt.Errorf("%w: %w", errUnreadableRefreshToken, err)
		}
		rctx, cancel := context.WithTimeout(h.tokenCtx(ctx), refreshTimeout)
		defer cancel()
		tok, err := h.oauth2Config.TokenSource(rctx, &oauth2.Token{RefreshToken: s.Token}).Token()
		if err != nil {
			return "", err
		}
		fresh, signedIn = tok, s.Scopes
		return encrypt(h.refreshKey(), sealedRefresh{Token: tok.RefreshToken, Scopes: s.Scopes})
	})
	switch {
	case err == nil:
		if !claimed {
			slog.DebugContext(ctx, "session re-check skipped: another replica holds it or already re-checked it", "email", d.Email)
			return false, true
		}
		if h.predatesScopes(signedIn, fresh) {
			slog.InfoContext(ctx, "session signed in before scopes the gateway now requests; ending it so the next sign-in grants them",
				"email", d.Email, "signedIn", signedIn, "granted", fresh.Extra("scope"))
			h.dropSession(ctx, d)
			return false, false
		}
		h.resyncGroups(ctx, d, fresh)
		return false, false
	case errors.Is(err, errUnreadableRefreshToken):
		slog.WarnContext(ctx, "session refresh token unreadable; ending session", "email", d.Email, "error", err)
	case refused(err):
		slog.InfoContext(ctx, "identity provider refused session refresh; ending session", "email", d.Email, "error", err)
	default:
		slog.WarnContext(ctx, "session refresh failed; retrying with backoff", "email", d.Email, "error", err)
		return true, false
	}
	h.dropSession(ctx, d)
	return false, false
}

// sealedRefresh is what auth_sessions.refresh_token seals: the IdP's refresh token and the scopes its sign-in requested.
type sealedRefresh struct {
	Token  string   `json:"rt"`
	Scopes []string `json:"scopes"`
}

// unsealRefresh opens a sealed refresh token; a row sealed before scopes were recorded holds the bare token.
func (h *Handler) unsealRefresh(sealed string) (sealedRefresh, error) {
	var s sealedRefresh
	if err := decrypt(h.refreshKey(), sealed, &s); err == nil && s.Token != "" {
		return s, nil
	}
	s = sealedRefresh{}
	err := decrypt(h.refreshKey(), sealed, &s.Token)
	return s, err
}

// predatesScopes reports a session whose sign-in requested fewer scopes than the gateway requests now: a refresh
// keeps the sign-in's scopes, so only a new sign-in can grant them.
func (h *Handler) predatesScopes(signedIn []string, tok *oauth2.Token) bool {
	if signedIn != nil {
		for _, s := range h.oauth2Config.Scopes {
			if !slices.Contains(signedIn, s) {
				return true
			}
		}
		return false
	}
	return h.legacyPredatesScopes(tok)
}

// legacyPredatesScopes judges a row sealed before sign-in scopes were recorded by the scope its refresh was granted.
// An IdP may drop a scope it never grants, which ends such a session once; its next sign-in records the scopes.
func (h *Handler) legacyPredatesScopes(tok *oauth2.Token) bool {
	if h.config.GroupsClaim == "" || tok == nil {
		return false
	}
	raw, _ := tok.Extra("scope").(string)
	if raw == "" {
		return false
	}
	granted := strings.Fields(raw)
	for _, s := range h.oauth2Config.Scopes {
		if s != "offline_access" && !slices.Contains(granted, s) {
			return true
		}
	}
	return false
}

// resyncGroups records the groups a re-check's fresh token carries, from its ID token, else userinfo. Groups it
// cannot read leave the stored ones in place until the next re-check.
func (h *Handler) resyncGroups(ctx context.Context, d DueSession, tok *oauth2.Token) {
	if h.roleSyncFn == nil || h.config.GroupsClaim == "" || tok == nil || d.UserID == "" {
		return
	}
	groups, ok := h.groupsOf(ctx, tok)
	if !ok {
		slog.WarnContext(ctx, "session re-check could not read groups; keeping the stored ones", "email", d.Email)
		return
	}
	if err := h.roleSyncFn(ctx, &User{ID: d.UserID, Email: d.Email}, groups); err != nil {
		slog.WarnContext(ctx, "session re-check could not store groups", "email", d.Email, "error", err)
	}
}

// groupsOf reads the groups claim from tok's ID token when it carries one, else from userinfo.
func (h *Handler) groupsOf(ctx context.Context, tok *oauth2.Token) ([]string, bool) {
	if raw, _ := tok.Extra("id_token").(string); raw != "" && h.verifier != nil {
		if idToken, err := h.verifier.Verify(h.tokenCtx(ctx), raw); err == nil {
			var all map[string]any
			if idToken.Claims(&all) == nil {
				if groups, found := claimStrings(all, h.config.GroupsClaim); found {
					return groups, groups != nil
				}
			}
		}
	}
	if h.provider == nil {
		return nil, false
	}
	rctx, cancel := context.WithTimeout(h.tokenCtx(ctx), refreshTimeout)
	defer cancel()
	info, err := h.provider.UserInfo(rctx, oauth2.StaticTokenSource(tok))
	if err != nil {
		return nil, false
	}
	var all map[string]any
	if info.Claims(&all) != nil {
		return nil, false
	}
	groups, found := claimStrings(all, h.config.GroupsClaim)
	if !found {
		return []string{}, true
	}
	return groups, groups != nil
}

func (h *Handler) dropSession(ctx context.Context, d DueSession) {
	if err := h.sessions.Delete(ctx, d.ID); err != nil {
		slog.ErrorContext(ctx, "deleting refused session failed", "email", d.Email, "error", err)
	}
}

// refused reports the IdP rejecting the refresh token itself, as opposed to failing to answer.
// Dex answers invalid_request for a token already redeemed or unknown to it.
func refused(err error) bool {
	var re *oauth2.RetrieveError
	if !errors.As(err, &re) {
		return false
	}
	switch re.ErrorCode {
	case "invalid_grant", "invalid_request", "access_denied":
		return true
	}
	return false
}

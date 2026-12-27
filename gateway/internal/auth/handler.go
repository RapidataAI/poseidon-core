package auth

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
	"golang.org/x/oauth2"

	"github.com/RapidataAI/poseidon-core/internal/podauth"
	"github.com/RapidataAI/poseidon-core/pkg/hostutil"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
)

// Handler provides HTTP handlers for the OIDC authentication flow.
type Handler struct {
	config             Config
	provider           *oidc.Provider
	oauth2Config       oauth2.Config
	verifier           *oidc.IDTokenVerifier
	endSessionEndpoint string // from OIDC discovery, empty if not supported

	// activityFn is called (debounced) when a vessel is accessed, to reset its idle timer.
	activityFn func(vesselName string)
	// activityMu guards lastTouch, lastPrune and lazy init of activitySem.
	activityMu  sync.Mutex
	lastTouch   map[string]time.Time
	lastPrune   time.Time
	activitySem chan struct{}

	// resolveFn turns a verified login into its person (User.ID); its error refuses the login.
	resolveFn UserResolver

	// roleSyncFn, when set, records the person's IdP groups as roles at login; its error refuses the login.
	roleSyncFn func(ctx context.Context, user *User, groups []string) error

	// roleResolverFn, when set, attaches the person's highest resolved role to /api/auth/user.
	roleResolverFn func(ctx context.Context, userID string) string
	// hiddenModulesFn, when set, lists the running modules the person may not open, for /api/auth/user.
	hiddenModulesFn func(ctx context.Context, userID string) []string

	// auditLog receives browser access.start lines; nil means slog.Default().
	auditLog *slog.Logger

	// vesselGate says whether a person may reach a vessel's subdomains; nil lets every signed-in user.
	vesselGate VesselGate
	// podKey is the key a vessel's audit proxy checks podauth headers with; nil signs none.
	podKey PodKey
	// moduleHost reports a host a module serves whole; nil knows none.
	moduleHost func(host string) bool

	// tokenClient adds the client assertion to token requests; nil for the other methods.
	tokenClient *http.Client

	sessions SessionStore
	cache    sessionCache
	// refreshRetries is touched only by RunRevalidation's goroutine.
	refreshRetries map[int64]refreshRetry
	now            func() time.Time
	local          *localAuth
}

// VesselGate reports whether userID may open the named vessel's exposure, "" being its terminal.
// A name that is no vessel must answer true: other hosts share the domain.
type VesselGate func(ctx context.Context, userID, vessel, exposure string) (bool, error)

// SetVesselGate wires the check /auth/verify runs on every vessel subdomain request.
func (h *Handler) SetVesselGate(g VesselGate) { h.vesselGate = g }

// PodKey returns the named vessel's pod-auth key, or nil when there is no such vessel.
type PodKey func(ctx context.Context, vessel string) ([]byte, error)

// SetPodKey lets /auth/verify sign the requests it admits to a vessel (internal/podauth).
func (h *Handler) SetPodKey(k PodKey) { h.podKey = k }

// UserResolver finds or creates the person behind a verified login of issuer and sets user.ID
// (and the stored email and name); a *LoginRefusal error tells the person why they can't sign in.
type UserResolver func(ctx context.Context, issuer string, user *User) error

// LoginRefusal is a resolver's refusal the sign-in page shows as is.
type LoginRefusal struct{ Message string }

func (e *LoginRefusal) Error() string { return e.Message }

// SetUserResolver wires sign-in to the person store; without one no session starts.
func (h *Handler) SetUserResolver(fn UserResolver) { h.resolveFn = fn }

// resolveUser sets user.ID, writing the refusal page itself when it fails.
func (h *Handler) resolveUser(w http.ResponseWriter, r *http.Request, issuer string, user *User) bool {
	ctx := r.Context()
	var err error
	if h.resolveFn == nil {
		err = errors.New("no user resolver wired")
	} else {
		err = h.resolveFn(ctx, issuer, user)
	}
	if err == nil && user.ID == "" {
		err = errors.New("user resolver set no id")
	}
	if err == nil {
		return true
	}
	if refusal := (*LoginRefusal)(nil); errors.As(err, &refusal) {
		slog.WarnContext(ctx, "login refused", "sub", user.Sub, "reason", refusal.Message)
		h.loginError(w, r, http.StatusForbidden, refusal.Message)
		return false
	}
	slog.ErrorContext(ctx, "failed to resolve user at login", "sub", user.Sub, "error", err)
	h.loginError(w, r, http.StatusServiceUnavailable, "Poseidon couldn't look up your account.")
	return false
}

// SetRoleSync registers the hook that turns a login's groups into roles. It fails closed:
// a login whose roles could not be recorded is refused, so a withdrawn group never outlives sign-in.
func (h *Handler) SetRoleSync(fn func(ctx context.Context, user *User, groups []string) error) {
	h.roleSyncFn = fn
}

// activityDebounce is the minimum interval between K8s status updates per vessel.
const (
	activityDebounce      = 5 * time.Minute
	activityPruneInterval = time.Minute
	maxConcurrentActivity = 16
)

// SetActivityNotifier registers a callback that is called (at most once per debounce
// interval per vessel) whenever an authenticated request reaches a session subdomain.
// The gateway uses this to keep LastActivityTime fresh so the operator doesn't idle
// out vessels that are actively in use.
func (h *Handler) SetActivityNotifier(fn func(vesselName string)) {
	h.activityFn = fn
}

// scheduleActivity runs activityFn asynchronously at most once per debounce interval per vessel,
// bounded to maxConcurrentActivity concurrent calls.
func (h *Handler) scheduleActivity(vesselName string) {
	if h.activityFn == nil || vesselName == "" {
		return
	}
	now := h.nowTime()
	h.activityMu.Lock()
	if h.lastTouch == nil {
		h.lastTouch = make(map[string]time.Time)
	}
	if h.activitySem == nil {
		h.activitySem = make(chan struct{}, maxConcurrentActivity)
	}
	if h.lastPrune.IsZero() || now.Sub(h.lastPrune) >= activityPruneInterval {
		for k, ts := range h.lastTouch {
			if now.Sub(ts) >= activityDebounce {
				delete(h.lastTouch, k)
			}
		}
		h.lastPrune = now
	}
	if last, ok := h.lastTouch[vesselName]; ok && now.Sub(last) < activityDebounce {
		h.activityMu.Unlock()
		return
	}
	select {
	case h.activitySem <- struct{}{}:
	default:
		h.activityMu.Unlock()
		return
	}
	h.lastTouch[vesselName] = now
	sem := h.activitySem
	fn := h.activityFn
	h.activityMu.Unlock()

	go func() {
		defer func() { <-sem }()
		fn(vesselName)
	}()
}

// oidcHTTPTimeout bounds every outbound OIDC call (discovery, JWKS, token exchange, UserInfo).
const oidcHTTPTimeout = 15 * time.Second

// NewHandler initializes the OIDC provider via discovery and returns an AuthHandler.
func NewHandler(ctx context.Context, cfg Config) (*Handler, error) {
	baseClient := &http.Client{Timeout: oidcHTTPTimeout}
	provider, err := oidc.NewProvider(oidc.ClientContext(ctx, baseClient), cfg.IssuerURL)
	if err != nil {
		return nil, fmt.Errorf("discovering OIDC provider at %s: %w", cfg.IssuerURL, err)
	}

	oauth2Config := oauth2.Config{
		ClientID:    cfg.ClientID,
		Endpoint:    provider.Endpoint(),
		Scopes:      cfg.requestedScopes(),
		RedirectURL: cfg.RedirectURL,
	}
	tokenClient := baseClient
	switch cfg.ClientAuth {
	case ClientAuthSecret:
		oauth2Config.ClientSecret = cfg.ClientSecret
	case ClientAuthAssertion:
		if _, err := readAssertion(cfg.ClientAssertionFile); err != nil {
			return nil, err
		}
		oauth2Config.Endpoint.AuthStyle = oauth2.AuthStyleInParams
		tokenClient = &http.Client{
			Timeout: oidcHTTPTimeout,
			Transport: assertionTransport{
				base: http.DefaultTransport, tokenURL: oauth2Config.Endpoint.TokenURL, file: cfg.ClientAssertionFile,
			},
		}
	default:
		oauth2Config.Endpoint.AuthStyle = oauth2.AuthStyleInParams
	}

	verifier := provider.Verifier(&oidc.Config{
		ClientID: cfg.ClientID,
	})

	// Extract end_session_endpoint from OIDC discovery for RP-Initiated Logout.
	var discovery struct {
		EndSessionEndpoint string `json:"end_session_endpoint"`
	}
	if err := provider.Claims(&discovery); err != nil {
		slog.WarnContext(ctx, "failed to read OIDC discovery claims", "error", err)
	}

	return &Handler{
		config:             cfg,
		provider:           provider,
		oauth2Config:       oauth2Config,
		verifier:           verifier,
		endSessionEndpoint: discovery.EndSessionEndpoint,
		tokenClient:        tokenClient,
	}, nil
}

// HandleLogin initiates the OIDC authorization code flow with PKCE, or serves local login when configured.
func (h *Handler) HandleLogin(w http.ResponseWriter, r *http.Request) {
	// Flow state and the session cookie live on the dashboard host alone, so sign-in starts there.
	if !h.onDashboard(r) {
		http.Redirect(w, r, h.config.DashboardURL+"/auth/login?"+r.URL.RawQuery, http.StatusFound)
		return
	}
	if r.Method == http.MethodGet && h.handOff(w, r) {
		return
	}
	if h.local != nil {
		h.handleLocalLogin(w, r)
		return
	}
	// Only a real top-level navigation may start a flow. Anything else that
	// lands here — a polling XHR chasing a 302, a prefetch, an <img> — mints a
	// state cookie it can never complete the flow with, and before flows were
	// namespaced that cookie overwrote the one the human's login tab was
	// holding. Refusing here is the belt to RequireAuthAPI's braces: no new
	// 302-to-login path can resurrect the lockout.
	if mode := r.Header.Get("Sec-Fetch-Mode"); mode != "" && mode != "navigate" {
		slog.DebugContext(r.Context(), "refusing to start an OIDC flow for a non-navigation request",
			"sec_fetch_mode", mode, "path", r.URL.Path)
		WriteUnauthorized(w)
		return
	}

	// Generate random state for CSRF protection
	state, err := randomHex(32)
	if err != nil {
		slog.ErrorContext(r.Context(), "failed to generate state", "error", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}

	// Generate nonce for ID token replay protection
	nonce, err := randomHex(32)
	if err != nil {
		slog.ErrorContext(r.Context(), "failed to generate nonce", "error", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}

	// Generate PKCE code verifier and challenge (RFC 7636)
	codeVerifier, err := randomURLSafe(64)
	if err != nil {
		slog.ErrorContext(r.Context(), "failed to generate code verifier", "error", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	codeChallenge := computeS256Challenge(codeVerifier)

	// A flow id namespaces this attempt's state cookie and rides along in the
	// `state` parameter so the callback can find its own cookie among any
	// siblings left by other tabs.
	flowID, err := randomHex(8)
	if err != nil {
		slog.ErrorContext(r.Context(), "failed to generate flow id", "error", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}

	// Store flow state in an encrypted cookie
	redirectTo := h.safeRedirect(r.URL.Query().Get("rd"))

	fs := &flowState{
		State:        state,
		Nonce:        nonce,
		CodeVerifier: codeVerifier,
		RedirectTo:   redirectTo,
	}

	if err := setStateCookie(w, h.config.CookieSecret, flowID, fs); err != nil {
		slog.ErrorContext(r.Context(), "failed to set state cookie", "error", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}

	// Redirect to the identity provider
	authURL := h.oauth2Config.AuthCodeURL(flowID+"."+state,
		oauth2.SetAuthURLParam("nonce", nonce),
		oauth2.SetAuthURLParam("code_challenge", codeChallenge),
		oauth2.SetAuthURLParam("code_challenge_method", "S256"),
	)

	http.Redirect(w, r, authURL, http.StatusFound)
}

// HandleCallback handles the OIDC callback after the user authenticates.
func (h *Handler) HandleCallback(w http.ResponseWriter, r *http.Request) {
	if h.local != nil {
		http.NotFound(w, r)
		return
	}
	ctx := r.Context()

	// Check for errors from the identity provider
	if errCode := r.URL.Query().Get("error"); errCode != "" {
		errDesc := r.URL.Query().Get("error_description")
		if errCode == "access_denied" {
			slog.InfoContext(ctx, "OIDC sign-in refused: no Poseidon grant", "description", errDesc)
			h.noAccess(w, r)
			return
		}
		slog.ErrorContext(ctx, "OIDC authorization error", "error", errCode, "description", errDesc)
		h.loginError(w, r, http.StatusForbidden, "The identity provider refused the sign-in: "+errDesc+".")
		return
	}

	code := r.URL.Query().Get("code")
	state := r.URL.Query().Get("state")

	if code == "" || state == "" {
		http.Error(w, "missing code or state parameter", http.StatusBadRequest)
		return
	}

	// Read and verify the flow state belonging to THIS attempt.
	flowID, wantState := splitFlowState(state)
	fs, err := readStateCookie(r, h.config.CookieSecret, flowID)
	if err != nil {
		slog.ErrorContext(ctx, "failed to read state cookie", "error", err, "flow", flowID)
		h.loginError(w, r, http.StatusBadRequest,
			"Your login attempt expired before it could finish.")
		return
	}

	if subtle.ConstantTimeCompare([]byte(wantState), []byte(fs.State)) != 1 {
		slog.ErrorContext(ctx, "state mismatch", "flow", flowID)
		h.loginError(w, r, http.StatusBadRequest,
			"That login attempt didn't match the one this browser started.")
		return
	}

	// The IdP revokes every token of the user's grant when a code is redeemed twice, so a reload
	// of a failed callback must stop at the cookie check, not reach the token endpoint again.
	clearStateCookie(w, stateCookieName(flowID))
	token, err := h.oauth2Config.Exchange(h.tokenCtx(ctx), code,
		oauth2.SetAuthURLParam("code_verifier", fs.CodeVerifier),
	)
	if err != nil {
		slog.ErrorContext(ctx, "failed to exchange code for token", "error", err)
		h.loginError(w, r, http.StatusBadGateway, "The identity provider didn't answer the sign-in.")
		return
	}

	// Extract and verify the ID token
	rawIDToken, ok := token.Extra("id_token").(string)
	if !ok {
		slog.ErrorContext(ctx, "no id_token in token response")
		http.Error(w, "no id_token in response", http.StatusInternalServerError)
		return
	}

	idToken, err := h.verifier.Verify(ctx, rawIDToken)
	if err != nil {
		slog.ErrorContext(ctx, "failed to verify id_token", "error", err)
		http.Error(w, "invalid id_token", http.StatusInternalServerError)
		return
	}

	// Verify nonce
	if subtle.ConstantTimeCompare([]byte(idToken.Nonce), []byte(fs.Nonce)) != 1 {
		slog.ErrorContext(ctx, "nonce mismatch", "flow", flowID)
		http.Error(w, "nonce mismatch — possible replay attack", http.StatusBadRequest)
		return
	}

	// Extract user claims from the ID token. Some OIDC providers (notably
	// OpenIddict in some setups) only put `sub` in the ID token
	// and require a separate UserInfo call for `name`/`email`.
	user, groups, groupsFound, verified, err := extractUser(idToken, h.config.GroupsClaim)
	if err != nil {
		slog.ErrorContext(ctx, "failed to extract user claims", "error", err)
		http.Error(w, "failed to read user info", http.StatusInternalServerError)
		return
	}
	if verified == claimFalse {
		slog.WarnContext(ctx, "login refused: unverified email in id_token", "sub", user.Sub)
		h.loginError(w, r, http.StatusForbidden, "Your email address must be verified before signing in.")
		return
	}

	if user.Email == "" {
		verified = claimAbsent // a verified claim speaks for the email it came with
	}
	groupsMissing := h.config.GroupsClaim != "" && !groupsFound
	if user.Email == "" || user.Name == "" || groupsMissing || verified == claimAbsent {
		var ok bool
		var infoVerified claimState
		if groups, infoVerified, ok = h.enrichFromUserInfo(w, r, token, idToken.Subject, user, groups, groupsMissing); !ok {
			return
		}
		if verified == claimAbsent {
			verified = infoVerified
		}
	}
	if verified != claimTrue && !h.config.TrustUnverifiedEmail {
		slog.WarnContext(ctx, "login refused: identity provider did not verify the email", "sub", user.Sub)
		h.loginError(w, r, http.StatusForbidden, "Your identity provider did not confirm that your email address is verified.")
		return
	}

	if user.Email == "" {
		slog.ErrorContext(ctx, "login resolved no email; refusing session", "sub", user.Sub)
		http.Error(w, "identity provider returned no email for this login — try again or contact the platform team", http.StatusBadGateway)
		return
	}
	user.EmailVerified = verified == claimTrue
	if !h.resolveUser(w, r, h.config.IssuerURL, user) {
		return
	}

	slog.InfoContext(ctx, "user authenticated", "user_id", user.ID, "sub", user.Sub, "email", user.Email, "name", user.Name)
	if h.roleSyncFn != nil {
		if err := h.syncRoles(ctx, user, groups); err != nil {
			slog.ErrorContext(ctx, "failed to record IdP roles; refusing session",
				"email", user.Email, "claim", h.config.GroupsClaim, "error", err)
			h.loginError(w, r, http.StatusServiceUnavailable, "Poseidon couldn't read your roles from your identity provider.")
			return
		}
	}

	refreshToken := token.RefreshToken
	if !h.config.UseRefreshToken {
		refreshToken = ""
	}
	if err := h.startSession(ctx, w, user, refreshToken); err != nil {
		slog.ErrorContext(ctx, "failed to start session", "error", err)
		h.loginError(w, r, http.StatusServiceUnavailable, "Poseidon couldn't save your session.")
		return
	}
	clearStateCookies(w, r)

	// Redirect to the original destination
	http.Redirect(w, r, h.postLoginRedirect(ctx, user.ID, fs.RedirectTo), http.StatusFound)
}

// HandleVerify checks the auth cookie for Envoy Gateway extAuth (/auth/verify/<path>) and returns user identity headers.
// It also notifies the activity tracker so the operator resets the idle timer.
func (h *Handler) HandleVerify(w http.ResponseWriter, r *http.Request) {
	orig := &url.URL{
		Scheme:   h.sessionScheme(),
		Host:     r.Host,
		Path:     "/" + strings.TrimPrefix(r.URL.Path, VerifyPathPrefix),
		RawQuery: r.URL.RawQuery,
	}
	var vessel string
	if orig.Hostname() != "" {
		vessel = hostutil.VesselNameFromHost(orig.Hostname(), h.sessionBase())
	}
	if orig.Path == HandoffPath {
		h.spendTicket(w, r, orig.Host, r.URL.Query())
		return
	}
	isExactWakePath := orig.Path == wakeAuthPath &&
		"/"+strings.TrimPrefix(r.URL.EscapedPath(), VerifyPathPrefix) == wakeAuthPath
	user, ok := h.hostUser(r, orig.Host)
	viaWakeAuth := false
	if !ok && isExactWakePath && vessel != "" {
		user, ok = h.verifyWakeAuth(r.Header.Get(HeaderWakeAuth), vessel, h.nowTime())
		viaWakeAuth = ok
	}
	if !ok {
		rd := orig.String()
		if orig.Path == wakeAuthPath {
			rd = (&url.URL{Scheme: orig.Scheme, Host: orig.Host, Path: "/"}).String()
		}
		h.startHandoff(w, r, rd)
		return
	}
	if h.vesselGate != nil {
		if vessel == "" {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		exposure := hostutil.SessionExposure(orig.Hostname(), h.sessionBase())
		ok, gerr := h.vesselGate(r.Context(), user.ID, vessel, exposure)
		if gerr != nil {
			slog.ErrorContext(r.Context(), "auth verify: vessel access check failed", "vessel", vessel, "err", gerr)
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		if !ok {
			w.WriteHeader(http.StatusForbidden)
			return
		}
	}

	// Envoy copies only the headers this response names, so clear them to block client spoofing.
	w.Header().Set(HeaderWakeAuth, "")
	w.Header().Set(HeaderAccessID, "")
	w.Header().Set(podauth.Header, "")
	h.applyVerifyCookies(w, r, user, vessel, viaWakeAuth)
	w.Header().Set("X-Auth-User-Sub", user.Sub)
	w.Header().Set("X-Auth-User-Email", user.Email)
	w.Header().Set("X-Auth-User-Name", user.Name)
	if !viaWakeAuth && !isExactWakePath {
		if err := h.auditBrowserAccess(w, r, user, orig); err != nil {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
	}
	w.WriteHeader(http.StatusOK)

	h.scheduleActivity(vessel)
}

// VerifyPathPrefix is /auth/verify as Envoy's extAuth calls it, with the original path appended.
const VerifyPathPrefix = "/auth/verify/"

// sessionBase is the domain vessel hosts sit under: "<vessel>.<base>", "<exposure>.<vessel>.<base>".
func (h *Handler) sessionBase() string {
	return strings.TrimPrefix(h.config.SessionBaseDomain, ".")
}

// sessionScheme is the scheme of every vessel and module host.
func (h *Handler) sessionScheme() string {
	if h.config.SessionScheme == "" {
		return hostutil.SchemeHTTPS
	}
	return h.config.SessionScheme
}

// signPodAuth sets podauth.Header for a request bound for a vessel and reports whether the
// vessel's audit proxy will admit it.
func (h *Handler) signPodAuth(w http.ResponseWriter, r *http.Request, orig *url.URL, accessID string) (bool, error) {
	if h.podKey == nil {
		return true, nil
	}
	if orig == nil {
		return false, nil
	}
	site, ok := hostutil.SessionSite(orig.Hostname(), h.sessionBase())
	if !ok {
		return true, nil
	}
	vessel, _ := hostutil.SessionVessel(orig.Hostname(), h.sessionBase())
	key, err := h.podKey(r.Context(), vessel)
	if err != nil {
		slog.WarnContext(r.Context(), "auth verify: pod-auth key lookup failed", "vessel", vessel, "err", err)
		if site == vessel || site == "code."+vessel {
			return false, err
		}
		return false, nil
	}
	if len(key) == 0 {
		return false, nil
	}
	w.Header().Set(podauth.Header, podauth.Sign(key, site, accessID, h.clock().Add(podauth.TTL)))
	return true, nil
}

// HandleLogout clears the auth cookie and ends the session at the identity provider on POST.
// GET renders a non-mutating confirmation form so cross-site navigations cannot force logout.
func (h *Handler) HandleLogout(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		writeAuthPage(w, http.StatusOK, "Sign out of Poseidon", `
  <h1>Sign out of Poseidon</h1>
  <p>Confirm below to end your session.</p>
  <nav><form method="post" action="/auth/logout"><button type="submit">Sign out</button></form>
  <a class="secondary" href="/">Cancel</a></nav>`)
		return
	case http.MethodPost:
	default:
		w.Header().Set("Allow", "GET, POST")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	h.endSession(w, r)

	if h.endSessionEndpoint != "" {
		// Build the RP-Initiated Logout URL so the identity provider also
		// ends its session. After logout the provider redirects back here.
		logoutURL, err := url.Parse(h.endSessionEndpoint)
		if err == nil {
			q := logoutURL.Query()
			q.Set("client_id", h.config.ClientID)
			q.Set("post_logout_redirect_uri", h.config.PostLogoutRedirectURL)
			logoutURL.RawQuery = q.Encode()
			http.Redirect(w, r, logoutURL.String(), http.StatusFound)
			return
		}
		slog.WarnContext(r.Context(), "failed to parse end_session_endpoint, falling back to local logout", "error", err)
	}

	// Fallback: redirect to login page (not /) to avoid silent re-authentication.
	http.Redirect(w, r, "/auth/login", http.StatusFound)
}

// SetRoleResolver attaches the person's highest resolved platform role to /api/auth/user.
func (h *Handler) SetRoleResolver(fn func(ctx context.Context, userID string) string) {
	h.roleResolverFn = fn
}

// SetHiddenModules attaches the running modules the person may not open to /api/auth/user.
func (h *Handler) SetHiddenModules(fn func(ctx context.Context, userID string) []string) {
	h.hiddenModulesFn = fn
}

// HandleUserInfo returns the current user's identity as JSON.
// Used by the dashboard to display the logged-in user.
func (h *Handler) HandleUserInfo(w http.ResponseWriter, r *http.Request) {
	user, ok := h.activeSessionUser(w, r)
	if !ok {
		WriteUnauthorized(w)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	out := struct {
		User
		Role          string   `json:"role,omitempty"`
		HiddenModules []string `json:"hiddenModules,omitempty"`
	}{User: *user}
	if h.roleResolverFn != nil {
		out.Role = h.roleResolverFn(r.Context(), user.ID)
	}
	if h.hiddenModulesFn != nil {
		out.HiddenModules = h.hiddenModulesFn(r.Context(), user.ID)
	}
	json.NewEncoder(w).Encode(out)
}

// splitFlowState separates the flow id from the CSRF state in the `state`
// parameter ("<flowID>.<state>"). A value with no separator has no flow id, so
// its cookie lookup fails and the callback reports an expired attempt.
func splitFlowState(v string) (flowID, state string) {
	id, rest, ok := strings.Cut(v, ".")
	if !ok {
		return "", v
	}
	return id, rest
}

// safeRedirect confines a post-login destination to Poseidon. `rd` reaches us
// straight from the query string, so without this a crafted
// /auth/login?rd=https://evil.example link would hand an authenticated user —
// and the Referer of a page that just completed SSO — to another site.
//
// Two shapes survive: a rooted local path, and an absolute URL on the session scheme,
// on the dashboard host or a host under the session base, where /auth/verify sends a
// person who has no cookie for it yet.
func (h *Handler) safeRedirect(rd string) string {
	if rd == "" {
		return "/"
	}
	if strings.HasPrefix(rd, "/") {
		// "//host" and `/\host` are scheme-relative URLs, not local paths.
		if strings.HasPrefix(rd, "//") || strings.HasPrefix(rd, `/\`) {
			return "/"
		}
		if u, err := url.Parse(rd); err != nil || u.Scheme != "" || u.Host != "" {
			return "/"
		}
		return rd
	}
	u, err := url.Parse(rd)
	if err != nil || u.Scheme != h.sessionScheme() || u.Host == "" {
		return "/"
	}
	if host := bareHost(u.Host); host != h.dashboardHost() && !h.handoffHost(host) {
		return "/"
	}
	// Envoy serves every other Poseidon host on the default port; another port is someone else's
	// listener, which on *.localhost is any process on the machine, and must never receive a ticket.
	if p := u.Port(); p != "" && (bareHost(u.Host) != h.dashboardHost() || p != dashboardPort(h.config.DashboardURL)) {
		return "/"
	}
	return rd
}

func dashboardPort(dashboardURL string) string {
	u, err := url.Parse(dashboardURL)
	if err != nil {
		return ""
	}
	return u.Port()
}

// postLoginRedirect is safeRedirect for a signed-in person: another Poseidon host is sent to
// HandoffPath to start its handoff, and one the vessel gate would refuse them, such as a
// stranger's vessel, sends them to "/" instead.
func (h *Handler) postLoginRedirect(ctx context.Context, userID, rd string) string {
	rd = h.safeRedirect(rd)
	u, err := url.Parse(rd)
	if err != nil || !u.IsAbs() || !h.handoffHost(u.Host) {
		return rd
	}
	if !h.mayOpen(ctx, userID, u.Host) {
		return "/"
	}
	return h.sessionScheme() + "://" + u.Host + HandoffPath + "?" + url.Values{"rd": {u.RequestURI()}}.Encode()
}

// authPage wraps a terminal auth page; it is self-contained because the SPA's assets sit
// behind the auth that just failed.
const authPage = `<!doctype html>
<html lang="en"><head><meta charset="utf-8">
<meta name="viewport" content="width=device-width,initial-scale=1">
<title>%s</title>
<style>
  :root { color-scheme: light dark; }
  body { margin:0; min-height:100vh; display:grid; place-items:center;
         font:16px/1.5 ui-sans-serif,system-ui,-apple-system,sans-serif;
         background:#fafafa; color:#18181b; }
  main { max-width:26rem; padding:2rem; text-align:center; }
  h1 { font-size:1.25rem; margin:0 0 .5rem; }
  p { margin:0 0 1.5rem; opacity:.75; }
  nav { display:flex; gap:.75rem; justify-content:center; flex-wrap:wrap; }
  nav form { margin:0; }
  a, button { display:inline-block; padding:.6rem 1.2rem; border-radius:.5rem; font:inherit; cursor:pointer;
      background:#18181b; color:#fafafa; text-decoration:none; font-weight:500;
      border:1px solid #18181b; }
  a.secondary, button.secondary { background:transparent; color:inherit; border-color:#d4d4d8; }
  @media (prefers-color-scheme: dark) {
    body { background:#09090b; color:#fafafa; }
    a, button { background:#fafafa; color:#18181b; border-color:#fafafa; }
    a.secondary, button.secondary { background:transparent; color:inherit; border-color:#3f3f46; }
  }
</style></head>
<body><main>%s</main></body></html>
`

func writeAuthPage(w http.ResponseWriter, status int, title, body string) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Frame-Options", "DENY")
	w.Header().Set("Content-Security-Policy", "frame-ancestors 'none'")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Referrer-Policy", "strict-origin-when-cross-origin")
	w.WriteHeader(status)
	fmt.Fprintf(w, authPage, html.EscapeString(title), body)
}

// loginError renders a dead end in the OIDC flow with a way back in, clearing the failed
// flow's cookies so the retry does not trip over them.
func (h *Handler) loginError(w http.ResponseWriter, r *http.Request, status int, detail string) {
	clearStateCookies(w, r)
	retry := "/auth/login"
	if rd := h.safeRedirect(r.URL.Query().Get("rd")); rd != "/" {
		retry += "?rd=" + url.QueryEscape(rd)
	}
	writeAuthPage(w, status, "Sign in to Poseidon", fmt.Sprintf(`
  <h1>Couldn&#39;t finish signing you in</h1>
  <p>%s Starting over should fix it.</p>
  <nav><a href="%s">Sign in again</a></nav>`,
		html.EscapeString(detail), html.EscapeString(retry)))
}

// noAccess answers identity's access_denied: the account signed in but holds no Poseidon
// grant. Retrying alone reuses the same identity session, so it also offers a sign-out.
func (h *Handler) noAccess(w http.ResponseWriter, r *http.Request) {
	clearStateCookies(w, r)
	writeAuthPage(w, http.StatusForbidden, "No access to Poseidon", `
  <h1>You don&#39;t have access to Poseidon</h1>
  <p>Your account signed in, but it hasn&#39;t been granted Poseidon access.
  Ask a Poseidon admin to grant you access, then try again.</p>
  <nav><a href="/auth/login">Try again</a>
  <form method="post" action="/auth/logout"><button class="secondary" type="submit">Use a different account</button></form></nav>`)
}

// enrichFromUserInfo fills missing email, name or groups from the OIDC UserInfo endpoint and says whether
// it verified user's email. ok=false: it already wrote a refusal (subject mismatch or unverified email).
func (h *Handler) enrichFromUserInfo(w http.ResponseWriter, r *http.Request, token *oauth2.Token, wantSub string, user *User, groups []string, groupsMissing bool) ([]string, claimState, bool) {
	ctx := r.Context()
	info, uerr := h.provider.UserInfo(h.tokenCtx(ctx), oauth2.StaticTokenSource(token))
	if uerr != nil {
		slog.WarnContext(ctx, "failed to fetch userinfo", "error", uerr)
		return groups, claimAbsent, true
	}
	if info.Subject == "" || info.Subject != wantSub {
		slog.ErrorContext(ctx, "userinfo subject mismatch; refusing claims", "sub", wantSub, "userinfo_sub", info.Subject)
		http.Error(w, "identity provider userinfo subject mismatch", http.StatusBadGateway)
		return groups, claimAbsent, false
	}
	var extra struct {
		Email             string          `json:"email"`
		EmailVerified     json.RawMessage `json:"email_verified"`
		Name              string          `json:"name"`
		PreferredUsername string          `json:"preferred_username"`
	}
	verified := claimAbsent
	if cerr := info.Claims(&extra); cerr == nil {
		state := parseClaimState(extra.EmailVerified)
		if state == claimFalse {
			slog.WarnContext(ctx, "login refused: unverified email in userinfo", "sub", user.Sub)
			h.loginError(w, r, http.StatusForbidden, "Your email address must be verified before signing in.")
			return groups, claimAbsent, false
		}
		if user.Email == "" {
			user.Email = extra.Email
		}
		if e := moduleapi.NormalizeEmail(extra.Email); e != "" && e == moduleapi.NormalizeEmail(user.Email) {
			verified = state
		}
		if user.Name == "" {
			user.Name = extra.Name
			if user.Name == "" {
				user.Name = extra.PreferredUsername
			}
		}
	} else {
		slog.WarnContext(ctx, "failed to parse userinfo claims", "error", cerr)
	}
	if groupsMissing {
		var all map[string]any
		if cerr := info.Claims(&all); cerr == nil {
			var found bool
			if groups, found = claimStrings(all, h.config.GroupsClaim); !found {
				groups = []string{}
			}
		}
	}
	return groups, verified, true
}

// claimState is a boolean claim as a provider sent it: absent (or unreadable), true or false.
type claimState int

const (
	claimAbsent claimState = iota
	claimTrue
	claimFalse
)

// parseClaimState reads a boolean claim sent as JSON true/false or as a "true"/"false" string (Cognito).
func parseClaimState(raw json.RawMessage) claimState {
	if s := strings.TrimSpace(string(raw)); s == "" || s == "null" {
		return claimAbsent
	}
	var b bool
	if err := json.Unmarshal(raw, &b); err == nil {
		if b {
			return claimTrue
		}
		return claimFalse
	}
	var str string
	if err := json.Unmarshal(raw, &str); err == nil {
		switch strings.ToLower(strings.TrimSpace(str)) {
		case "true":
			return claimTrue
		case "false":
			return claimFalse
		}
	}
	return claimAbsent
}

// extractUser reads user claims from a verified ID token, and the groups at groupsClaim
// when it is set (found false when the token lacks that claim).
func extractUser(idToken *oidc.IDToken, groupsClaim string) (*User, []string, bool, claimState, error) {
	var claims struct {
		Sub           string          `json:"sub"`
		Email         string          `json:"email"`
		EmailVerified json.RawMessage `json:"email_verified"`
		Name          string          `json:"name"`
	}

	if err := idToken.Claims(&claims); err != nil {
		return nil, nil, false, claimAbsent, fmt.Errorf("parsing claims: %w", err)
	}

	u := &User{
		Sub:   claims.Sub,
		Email: claims.Email,
		Name:  claims.Name,
	}
	verified := parseClaimState(claims.EmailVerified)
	if groupsClaim == "" {
		return u, nil, false, verified, nil
	}
	var all map[string]any
	if err := idToken.Claims(&all); err != nil {
		return nil, nil, false, claimAbsent, fmt.Errorf("parsing claims: %w", err)
	}
	groups, found := claimStrings(all, groupsClaim)
	return u, groups, found, verified, nil
}

// syncRoles records groups as the person's roles. nil groups means the claim could not be
// read (userinfo failed) or is malformed: syncing that as "no groups" would drop a viewer
// restriction, so it refuses instead.
func (h *Handler) syncRoles(ctx context.Context, user *User, groups []string) error {
	if groups == nil {
		return errUnreadGroups
	}
	return h.roleSyncFn(ctx, user, groups)
}

// errUnreadGroups refuses a login whose groups claim could not be read from either source.
var errUnreadGroups = errors.New("groups claim unreadable: userinfo failed or the claim is malformed")

// claimStrings reads the claim named path, else at path as a dotted path ("realm_access.roles"):
// a string is one group, a list of strings its groups. found is false when the claim is absent;
// a present claim of any other shape is found with nil groups, so the login is refused.
func claimStrings(claims map[string]any, path string) (groups []string, found bool) {
	if names, ok := claims["_claim_names"].(map[string]any); ok && names[path] != nil {
		return nil, true // too many groups for the token (Entra overage): unreadable here
	}
	v, ok := claims[path]
	if !ok {
		v, ok = lookupDotted(claims, path)
	}
	if !ok {
		return nil, false
	}
	switch t := v.(type) {
	case string:
		return []string{t}, true
	case []any:
		out := []string{}
		for _, e := range t {
			s, ok := e.(string)
			if !ok {
				return nil, true
			}
			out = append(out, s)
		}
		return out, true
	}
	return nil, true
}

func lookupDotted(claims map[string]any, path string) (any, bool) {
	var v any = claims
	for key := range strings.SplitSeq(path, ".") {
		m, ok := v.(map[string]any)
		if !ok {
			return nil, false
		}
		if v, ok = m[key]; !ok {
			return nil, false
		}
	}
	return v, true
}

// UserFromContext extracts the authenticated user from the request context.
// Returns nil if the user is not authenticated.
func UserFromContext(ctx context.Context) *User {
	user, _ := ctx.Value(userContextKey).(*User)
	return user
}

// randomHex generates n random bytes and returns them as a hex string.
func randomHex(n int) (string, error) {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

// randomURLSafe generates n random bytes and returns them as a URL-safe base64 string.
func randomURLSafe(n int) (string, error) {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

// computeS256Challenge computes the PKCE S256 code challenge from a verifier.
func computeS256Challenge(verifier string) string {
	h := sha256.Sum256([]byte(verifier))
	return base64.RawURLEncoding.EncodeToString(h[:])
}

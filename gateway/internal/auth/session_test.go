package auth

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"slices"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
	"golang.org/x/oauth2"
)

type memRow struct {
	id        int64
	hash      string
	prev      string
	u         User
	rt        string
	expires   time.Time
	validated time.Time
	rotated   time.Time
}

// memSessions is a SessionStore in memory; now is the store's clock, as Postgres's now() is.
type memSessions struct {
	mu         sync.Mutex
	rows       map[int64]*memRow
	refreshing map[int64]bool
	spent      map[string]bool
	nextID     int64
	now        func() time.Time
}

func newMemSessions() *memSessions {
	return &memSessions{rows: map[int64]*memRow{}, refreshing: map[int64]bool{}, now: time.Now}
}

func (m *memSessions) Create(_ context.Context, tokenHash []byte, u User, rt string, expires time.Time) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.nextID++
	m.rows[m.nextID] = &memRow{id: m.nextID, hash: string(tokenHash), u: u, rt: rt, expires: expires, validated: m.now(), rotated: m.now()}
	return nil
}

func (m *memSessions) Get(_ context.Context, tokenHash []byte, prevValidSince time.Time) (Session, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, r := range m.rows {
		current := r.hash == string(tokenHash)
		if current || (r.prev == string(tokenHash) && r.rotated.After(prevValidSince)) {
			return Session{ID: r.id, User: r.u, Current: current, ExpiresAt: r.expires, ValidatedAt: r.validated, RotatedAt: r.rotated}, true, nil
		}
	}
	return Session{}, false, nil
}

func (m *memSessions) GetByID(_ context.Context, id int64) (Session, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	r, ok := m.rows[id]
	if !ok {
		return Session{}, false, nil
	}
	return Session{ID: r.id, User: r.u, Current: true, ExpiresAt: r.expires, ValidatedAt: r.validated, RotatedAt: r.rotated}, true, nil
}

func (m *memSessions) SpendTicket(_ context.Context, nonce string, _ time.Time) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.spent == nil {
		m.spent = map[string]bool{}
	}
	fresh := !m.spent[nonce]
	m.spent[nonce] = true
	return fresh, nil
}

func (m *memSessions) Rotate(_ context.Context, id int64, current, next []byte, dueBefore time.Time) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	r, ok := m.rows[id]
	if !ok || r.hash != string(current) || r.rotated.After(dueBefore) {
		return false, nil
	}
	r.prev, r.hash, r.rotated = r.hash, string(next), m.now()
	return true, nil
}

func (m *memSessions) Delete(_ context.Context, id int64) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.rows, id)
	return nil
}

func (m *memSessions) ListDue(_ context.Context, before, activeSince time.Time, skipIDs []int64, limit int) ([]DueSession, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	rows := make([]*memRow, 0, len(m.rows))
	for _, r := range m.rows {
		if r.validated.Before(before) && r.rotated.After(activeSince) && r.rt != "" && r.expires.After(m.now()) && !slices.Contains(skipIDs, r.id) {
			rows = append(rows, r)
		}
	}
	sort.Slice(rows, func(i, j int) bool {
		if !rows[i].validated.Equal(rows[j].validated) {
			return rows[i].validated.Before(rows[j].validated)
		}
		return rows[i].id < rows[j].id
	})
	if len(rows) > limit {
		rows = rows[:limit]
	}
	out := make([]DueSession, len(rows))
	for i, r := range rows {
		out[i] = DueSession{ID: r.id, Email: r.u.Email, UserID: r.u.ID}
	}
	return out, nil
}

func (m *memSessions) Refresh(_ context.Context, id int64, dueBefore time.Time, redeem func(string) (string, error)) (bool, error) {
	m.mu.Lock()
	r, ok := m.rows[id]
	if !ok || m.refreshing[id] || !r.validated.Before(dueBefore) || r.rt == "" || !r.expires.After(m.now()) {
		m.mu.Unlock()
		return false, nil
	}
	m.refreshing[id] = true
	sealed := r.rt
	m.mu.Unlock()

	next, err := redeem(sealed)
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.refreshing, id)
	if err != nil {
		return true, err
	}
	r.rt, r.validated = next, m.now()
	return true, nil
}

func (m *memSessions) DeleteEnded(_ context.Context, inactiveBefore, graceBefore time.Time) (int64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var n int64
	for k, r := range m.rows {
		pastGrace := !graceBefore.IsZero() && r.validated.Before(graceBefore) && !m.refreshing[k]
		if !r.expires.After(m.now()) || !r.rotated.After(inactiveBefore) || pastGrace {
			delete(m.rows, k)
			n++
		}
	}
	return n, nil
}

func (m *memSessions) only(t *testing.T) *memRow {
	t.Helper()
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(m.rows) != 1 {
		t.Fatalf("want 1 session row, have %d", len(m.rows))
	}
	for _, r := range m.rows {
		return r
	}
	return nil
}

// fakeClock drives both the handler and the store, so expiry and staleness can be stepped over.
type fakeClock struct{ t time.Time }

func (c *fakeClock) now() time.Time          { return c.t }
func (c *fakeClock) advance(d time.Duration) { c.t = c.t.Add(d) }

func sessionHandler(t *testing.T) (*Handler, *memSessions, *fakeClock) {
	t.Helper()
	clk := &fakeClock{t: time.Date(2026, 11, 6, 12, 0, 0, 0, time.UTC)}
	store := newMemSessions()
	store.now = clk.now
	h := &Handler{config: Config{CookieSecret: key32, DashboardURL: "https://poseidon.example",
		SessionBaseDomain: "poseidon.example", Session: DefaultSessionConfig}, now: clk.now}
	h.SetSessionStore(store)
	return h, store, clk
}

// signIn starts a session for u and returns the recorder holding its Set-Cookie.
func signIn(t *testing.T, h *Handler, u *User, refreshToken string) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	if err := h.startSession(context.Background(), rec, u, refreshToken); err != nil {
		t.Fatalf("startSession: %v", err)
	}
	return rec
}

// sessionCookieName is the dashboard session cookie's name on HTTPS.
var sessionCookieName = scriptProofPrefix + DefaultSessionConfig.CookieName

// handoff is a browser's handoff to a host in flight: the ticket's query and the binding cookie
// the host left on that browser.
type handoff struct {
	query string
	bind  *http.Cookie
}

// ticketFor walks login's browser from host /x?y=1, through /auth/verify and the dashboard's
// /auth/login, up to the ticket; a zero handoff when it was sent anywhere else.
func ticketFor(t *testing.T, h *Handler, login *httptest.ResponseRecorder, host string) handoff {
	t.Helper()
	start := httptest.NewRequest(http.MethodGet, VerifyPathPrefix+"x?y=1", nil)
	start.Host = host
	w := httptest.NewRecorder()
	h.HandleVerify(w, start)
	var bind *http.Cookie
	for _, c := range w.Result().Cookies() {
		if strings.HasPrefix(c.Name, scriptProofPrefix+bindCookiePrefix) {
			bind = c
		}
	}
	loc, err := url.Parse(w.Header().Get("Location"))
	if err != nil || bind == nil {
		return handoff{}
	}
	req := requestWith(login)
	req.Host = "poseidon.example"
	req.URL = loc
	w = httptest.NewRecorder()
	h.HandleLogin(w, req)
	loc, err = url.Parse(w.Header().Get("Location"))
	if err != nil || loc.Host != host || loc.Path != HandoffPath {
		return handoff{}
	}
	return handoff{query: loc.RawQuery, bind: bind}
}

// spend is Envoy's extAuth call for HandoffPath on host from a browser holding cookies.
func spend(h *Handler, host, query string, cookies ...*http.Cookie) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodGet, VerifyPathPrefix+strings.TrimPrefix(HandoffPath, "/")+"?"+query, nil)
	req.Host = host
	for _, c := range cookies {
		if c != nil {
			req.AddCookie(c)
		}
	}
	w := httptest.NewRecorder()
	h.HandleVerify(w, req)
	return w
}

// hostCookieFrom runs the whole handoff for host and returns the host cookie, nil when none was set.
func hostCookieFrom(t *testing.T, h *Handler, login *httptest.ResponseRecorder, host string) *http.Cookie {
	t.Helper()
	ho := ticketFor(t, h, login, host)
	w := spend(h, host, ho.query, ho.bind)
	for _, c := range w.Result().Cookies() {
		if c.Name == "__Host-"+hostCookieBase && w.Header().Get("Location") == "/x?y=1" {
			return c
		}
	}
	return nil
}

// browse follows redirects from target the way a browser holding jar's host-only cookies would:
// /auth/login answers on every host, as the gateway's mux does, and the rest of a module host
// goes through ServeHandoff. It returns the
// last response.
func browse(t *testing.T, h *Handler, jar map[string][]*http.Cookie, target string) *httptest.ResponseRecorder {
	t.Helper()
	notFound := http.NotFoundHandler()
	var w *httptest.ResponseRecorder
	for range 8 {
		u, err := url.Parse(target)
		if err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequest(http.MethodGet, u.RequestURI(), nil)
		req.Host = u.Host
		for _, c := range jar[u.Host] {
			req.AddCookie(c)
		}
		w = httptest.NewRecorder()
		if u.Host == "poseidon.example" || strings.HasPrefix(u.Path, "/auth/") {
			h.HandleLogin(w, req)
		} else {
			h.ServeHandoff(notFound).ServeHTTP(w, req)
		}
		for _, c := range w.Result().Cookies() {
			jar[u.Host] = slices.DeleteFunc(jar[u.Host], func(o *http.Cookie) bool { return o.Name == c.Name })
			if c.MaxAge >= 0 {
				jar[u.Host] = append(jar[u.Host], c)
			}
		}
		loc, err := u.Parse(w.Header().Get("Location"))
		if w.Code != http.StatusFound || err != nil || loc.Host == u.Host {
			return w
		}
		target = loc.String()
	}
	return w
}

func requestWith(rec *httptest.ResponseRecorder) *http.Request {
	req := httptest.NewRequest(http.MethodGet, "/api/auth/user", nil)
	for _, c := range rec.Result().Cookies() {
		req.AddCookie(c)
	}
	return req
}

func TestSession_CookieCarriesOnlyAnOpaqueToken(t *testing.T) {
	h, store, _ := sessionHandler(t)
	rec := signIn(t, h, &User{Sub: "s1", Email: "ana@example.com", Name: "Ana"}, "rt-1")

	var c *http.Cookie
	for _, x := range rec.Result().Cookies() {
		if x.Name == sessionCookieName {
			c = x
		}
	}
	if c == nil {
		t.Fatal("no session cookie set")
	}
	if !c.HttpOnly || !c.Secure || c.SameSite != http.SameSiteLaxMode || c.Domain != "" || c.Path != "/" {
		t.Errorf("cookie flags: HttpOnly=%v Secure=%v SameSite=%v Domain=%q", c.HttpOnly, c.Secure, c.SameSite, c.Domain)
	}
	if c.MaxAge != int(DefaultSessionConfig.MaxLifetime.Seconds()) {
		t.Errorf("MaxAge = %d, want %d", c.MaxAge, int(DefaultSessionConfig.MaxLifetime.Seconds()))
	}
	if strings.Contains(c.Value, "ana") {
		t.Errorf("cookie value leaks the identity: %q", c.Value)
	}
	row := store.only(t)
	if row.rt == "" || strings.Contains(row.rt, "rt-1") {
		t.Errorf("refresh token stored as %q, want ciphertext", row.rt)
	}

	w := httptest.NewRecorder()
	h.HandleUserInfo(w, requestWith(rec))
	var u User
	if err := json.NewDecoder(w.Body).Decode(&u); err != nil || u.Email != "ana@example.com" || u.Name != "Ana" {
		t.Fatalf("userinfo = %d %+v %v", w.Code, u, err)
	}
}

func TestSession_RefusesUnknownExpiredAndStale(t *testing.T) {
	h, store, clk := sessionHandler(t)
	rec := signIn(t, h, &User{Sub: "s1", Email: "ana@example.com"}, "rt-1")

	forged := httptest.NewRequest(http.MethodGet, "/", nil)
	forged.AddCookie(&http.Cookie{Name: sessionCookieName, Value: "not-a-session"})
	if _, ok := h.sessionUser(forged); ok {
		t.Fatal("an unknown token was accepted")
	}
	legacy := sha256.Sum256([]byte("old-token"))
	if err := store.Create(context.Background(), legacy[:], User{Email: "ana@example.com"}, "rt", clk.now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	beforeCutover := httptest.NewRequest(http.MethodGet, "/", nil)
	beforeCutover.AddCookie(&http.Cookie{Name: sessionCookieName, Value: "old-token"})
	if _, ok := h.sessionUser(beforeCutover); ok {
		t.Fatal("a token an older gateway minted for the parent-domain cookie was accepted")
	}
	delete(store.rows, store.nextID)
	tossed := requestWith(rec)
	tossed.AddCookie(&http.Cookie{Name: sessionCookieName, Value: "attacker-session"})
	if _, ok := h.sessionUser(tossed); ok {
		t.Fatal("a request carrying two session cookies was accepted")
	}
	if _, ok := h.sessionUser(requestWith(rec)); !ok {
		t.Fatal("the session's own cookie alone was refused")
	}

	clk.advance(DefaultSessionConfig.RevalidateGrace + time.Second)
	if _, ok := h.sessionUser(requestWith(rec)); ok {
		t.Fatal("a session not re-validated within RevalidateGrace was accepted")
	}

	row := store.only(t)
	clk.advance(DefaultSessionConfig.MaxInactiveLifetime)
	row.validated = clk.now()
	if _, ok := h.sessionUser(requestWith(rec)); ok {
		t.Fatal("a session idle past MaxInactiveLifetime was accepted")
	}

	row.rotated = clk.now()
	clk.advance(DefaultSessionConfig.MaxLifetime)
	row.validated, row.rotated = clk.now(), clk.now()
	if _, ok := h.sessionUser(requestWith(rec)); ok {
		t.Fatal("a session past MaxLifetime was accepted")
	}
}

func TestSession_WithoutRefreshTokenEndsAtTheGrace(t *testing.T) {
	h, store, clk := sessionHandler(t)
	rec := signIn(t, h, &User{Sub: "s1", Email: "ana@example.com"}, "")
	if got := store.only(t).expires.Sub(clk.now()); got != DefaultSessionConfig.RevalidateGrace {
		t.Fatalf("lifetime = %v, want %v", got, DefaultSessionConfig.RevalidateGrace)
	}
	clk.advance(DefaultSessionConfig.RevalidateGrace)
	if _, ok := h.sessionUser(requestWith(rec)); ok {
		t.Fatal("an unrefreshable session outlived the grace")
	}
}

func sessionCookie(t *testing.T, rec *httptest.ResponseRecorder) *http.Cookie {
	t.Helper()
	for _, c := range rec.Result().Cookies() {
		if c.Name == sessionCookieName {
			return c
		}
	}
	return nil
}

func TestSession_RotatesTheTokenAndHonoursTheOldOneBriefly(t *testing.T) {
	h, store, clk := sessionHandler(t)
	login := signIn(t, h, &User{Sub: "s1", Email: "ana@example.com"}, "rt-1")

	early := httptest.NewRecorder()
	if _, ok := h.activeSessionUser(early, requestWith(login)); !ok || sessionCookie(t, early) != nil {
		t.Fatal("a fresh session must not rotate")
	}

	clk.advance(DefaultSessionConfig.RotationInterval)
	rotated := httptest.NewRecorder()
	if _, ok := h.activeSessionUser(rotated, requestWith(login)); !ok {
		t.Fatal("a due session was refused")
	}
	next := sessionCookie(t, rotated)
	if next == nil || next.Value == sessionCookie(t, login).Value {
		t.Fatal("a due session was not given a new token")
	}
	if got := store.only(t).rotated; !got.Equal(clk.now()) {
		t.Fatalf("rotated_at = %v, want now", got)
	}

	sibling := httptest.NewRecorder()
	if _, ok := h.activeSessionUser(sibling, requestWith(login)); !ok || sessionCookie(t, sibling) != nil {
		t.Fatal("a request still carrying the old token must pass without rotating again")
	}

	clk.advance(rotationGrace + time.Second)
	if _, ok := h.sessionUser(requestWith(login)); ok {
		t.Fatal("the pre-rotation token outlived the grace")
	}
	if _, ok := h.sessionUser(requestWith(rotated)); !ok {
		t.Fatal("the rotated token does not work")
	}
}

func TestSession_RotationKeepsAnActiveSessionAlive(t *testing.T) {
	h, store, clk := sessionHandler(t)
	rec := signIn(t, h, &User{Sub: "s1", Email: "ana@example.com"}, "rt-1")
	cfg := DefaultSessionConfig
	for elapsed := time.Duration(0); elapsed < cfg.MaxInactiveLifetime+time.Hour; elapsed += cfg.RotationInterval {
		clk.advance(cfg.RotationInterval)
		w := httptest.NewRecorder()
		if _, ok := h.activeSessionUser(w, requestWith(rec)); !ok {
			t.Fatalf("an active session was refused after %v", elapsed)
		}
		if c := sessionCookie(t, w); c != nil {
			rec = w
		}
		store.only(t).validated = clk.now()
	}
}

func TestLogout_EndsTheSessionServerSide(t *testing.T) {
	h, store, _ := sessionHandler(t)
	rec := signIn(t, h, &User{Sub: "s1", Email: "ana@example.com"}, "rt-1")
	if _, ok := h.sessionUser(requestWith(rec)); !ok {
		t.Fatal("session not live before logout")
	}
	const host = "ves-1.poseidon.example"
	onHost := httptest.NewRequest(http.MethodGet, "/", nil)
	onHost.Host = host
	onHost.AddCookie(hostCookieFrom(t, h, rec, host))
	if _, ok := h.hostUser(onHost, host); !ok {
		t.Fatal("host cookie not live before logout")
	}
	if _, ok := h.AuthenticatedUser(onHost); ok {
		t.Fatal("a vessel host's cookie signed in on the gateway's own routes")
	}
	// A module's own host, outside the session base: /auth/login there walks the whole handoff.
	const files = "files.example.org"
	h.SetModuleHosts(func(host string) bool { return host == files })
	jar := map[string][]*http.Cookie{"poseidon.example": rec.Result().Cookies()}
	if w := browse(t, h, jar, "https://"+files+"/auth/login?rd="+url.QueryEscape("https://"+files+"/a.html")); w.Header().Get("Location") != "/a.html" {
		t.Fatalf("module host handoff ended at %d %q", w.Code, w.Header().Get("Location"))
	}
	onModule := httptest.NewRequest(http.MethodGet, "/a.html", nil)
	onModule.Host = files
	for _, c := range jar[files] {
		onModule.AddCookie(c)
	}
	if u, ok := h.AuthenticatedUser(onModule); !ok || u.Email != "ana@example.com" {
		t.Fatal("the module host's cookie does not sign in on its host")
	}

	out := httptest.NewRecorder()
	logoutReq := requestWith(rec)
	logoutReq.Method = http.MethodPost
	h.HandleLogout(out, logoutReq)
	if len(store.rows) != 0 {
		t.Fatal("logout left the session row behind")
	}
	if _, ok := h.sessionUser(requestWith(rec)); ok {
		t.Fatal("the copied cookie still works after logout")
	}
	if _, ok := h.hostUser(onHost, host); ok {
		t.Fatal("a host cookie outlived the logout of its session")
	}
	if _, ok := h.AuthenticatedUser(onModule); ok {
		t.Fatal("a module host cookie outlived the logout of its session")
	}
}

// tokenServer answers refresh_token grants with respond, recording the tokens it was handed.
func tokenServer(t *testing.T, respond func(w http.ResponseWriter, refreshToken string)) (*httptest.Server, *[]string) {
	t.Helper()
	var seen []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseForm(); err != nil || r.Form.Get("grant_type") != "refresh_token" {
			t.Errorf("unexpected token request %v: %v", r.Form, err)
		}
		seen = append(seen, r.Form.Get("refresh_token"))
		respond(w, r.Form.Get("refresh_token"))
	}))
	t.Cleanup(srv.Close)
	return srv, &seen
}

func oauthError(w http.ResponseWriter, code string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusBadRequest)
	_ = json.NewEncoder(w).Encode(map[string]string{"error": code})
}

func TestRevalidate(t *testing.T) {
	tests := []struct {
		name      string
		respond   func(w http.ResponseWriter, rt string)
		wantAlive bool
		wantRT    string
		wantFresh bool
		// wantBackoff is each wait before the next re-check, after a failure as long as the IdP stays down.
		wantBackoff []time.Duration
	}{
		{
			name: "rotated token keeps the session",
			respond: func(w http.ResponseWriter, _ string) {
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(map[string]any{
					"access_token": "at", "token_type": "Bearer", "expires_in": 3600, "refresh_token": "rt-2",
				})
			},
			wantAlive: true, wantRT: "rt-2", wantFresh: true,
		},
		{
			name:    "grant withdrawn ends the session",
			respond: func(w http.ResponseWriter, _ string) { oauthError(w, "access_denied") },
		},
		{
			name:    "revoked refresh token ends the session",
			respond: func(w http.ResponseWriter, _ string) { oauthError(w, "invalid_grant") },
		},
		{
			name:    "token Dex no longer knows ends the session",
			respond: func(w http.ResponseWriter, _ string) { oauthError(w, "invalid_request") },
		},
		{
			name:      "identity down keeps the session and backs off",
			respond:   func(w http.ResponseWriter, _ string) { w.WriteHeader(http.StatusServiceUnavailable) },
			wantAlive: true, wantRT: "rt-1",
			wantBackoff: []time.Duration{time.Minute, 2 * time.Minute, 4 * time.Minute},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			srv, seen := tokenServer(t, tt.respond)
			h, store, clk := sessionHandler(t)
			h.oauth2Config = oauth2.Config{ClientID: "poseidon", Endpoint: oauth2.Endpoint{TokenURL: srv.URL, AuthStyle: oauth2.AuthStyleInParams}}
			rec := signIn(t, h, &User{Sub: "s1", Email: "ana@example.com"}, "rt-1")

			h.revalidateDue(context.Background())
			if len(*seen) != 0 {
				t.Fatal("a session validated just now was refreshed")
			}

			clk.advance(DefaultSessionConfig.RevalidateInterval + time.Second)
			h.revalidateDue(context.Background())
			if len(*seen) != 1 || (*seen)[0] != "rt-1" {
				t.Fatalf("token endpoint saw %v, want [rt-1]", *seen)
			}
			_, alive := h.sessionUser(requestWith(rec))
			if alive != tt.wantAlive {
				t.Fatalf("session alive = %v, want %v", alive, tt.wantAlive)
			}
			if !tt.wantAlive {
				if len(store.rows) != 0 {
					t.Fatal("refused session row was kept")
				}
				return
			}
			row := store.only(t)
			sealed, err := h.unsealRefresh(row.rt)
			if err != nil || sealed.Token != tt.wantRT {
				t.Fatalf("stored refresh token = %q (%v), want %q", sealed.Token, err, tt.wantRT)
			}
			if fresh := row.validated.Equal(clk.now()); fresh != tt.wantFresh {
				t.Fatalf("validated_at advanced = %v, want %v", fresh, tt.wantFresh)
			}
			for i, wait := range tt.wantBackoff {
				clk.advance(wait - time.Second)
				h.revalidateDue(context.Background())
				if len(*seen) != i+1 {
					t.Fatalf("re-checked %d times before the backoff of %v, want %d", len(*seen), wait, i+1)
				}
				clk.advance(time.Second)
				h.revalidateDue(context.Background())
				if len(*seen) != i+2 {
					t.Fatalf("re-checked %d times after the backoff of %v, want %d", len(*seen), wait, i+2)
				}
			}
		})
	}
}

// A re-check stores the groups its refreshed ID token carries; a token without them keeps the stored ones.
func TestRevalidate_ResyncsGroups(t *testing.T) {
	for name, tc := range map[string]struct {
		claims map[string]any
		want   [][]string
	}{
		"groups in the ID token":             {map[string]any{"groups": []string{"data-ops"}}, [][]string{{"data-ops"}}},
		"no ID token groups and no userinfo": {map[string]any{}, nil},
	} {
		t.Run(name, func(t *testing.T) {
			h, _, clk := sessionHandler(t)
			claims := map[string]any{"iss": "https://idp.example", "aud": "poseidon", "sub": "s1",
				"exp": clk.now().Add(time.Hour).Unix(), "iat": clk.now().Unix()}
			maps.Copy(claims, tc.claims)
			srv, _ := tokenServer(t, func(w http.ResponseWriter, _ string) {
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(map[string]any{"access_token": "at", "token_type": "Bearer", "expires_in": 3600,
					"refresh_token": "rt-2", "id_token": unsignedJWT(t, claims)})
			})
			h.oauth2Config = oauth2.Config{ClientID: "poseidon", Endpoint: oauth2.Endpoint{TokenURL: srv.URL, AuthStyle: oauth2.AuthStyleInParams}}
			h.config.GroupsClaim = "groups"
			h.verifier = oidc.NewVerifier("https://idp.example", &oidc.StaticKeySet{},
				&oidc.Config{ClientID: "poseidon", InsecureSkipSignatureCheck: true, Now: clk.now})
			var synced [][]string
			h.SetRoleSync(func(_ context.Context, u *User, groups []string) error {
				if u.ID != "u-1" {
					t.Errorf("synced groups for %q", u.ID)
				}
				synced = append(synced, groups)
				return nil
			})
			signIn(t, h, &User{ID: "u-1", Sub: "s1", Email: "ana@example.com"}, "rt-1")
			clk.advance(DefaultSessionConfig.RevalidateInterval + time.Second)
			h.revalidateDue(context.Background())
			if !reflect.DeepEqual(synced, tc.want) {
				t.Fatalf("synced %v, want %v", synced, tc.want)
			}
		})
	}
}

// A refresh keeps the scopes its sign-in requested, so a re-check ends a session that signed in before the gateway
// requested more. What the IdP grants decides only for rows sealed before sign-in scopes were recorded.
func TestRevalidate_EndsSessionPredatingRequestedScopes(t *testing.T) {
	old := []string{"openid", "profile", "email", "offline_access"}
	now := []string{"openid", "profile", "email", "groups", "offline_access"}
	for name, tc := range map[string]struct {
		signedIn  []string // nil: a row sealed before sign-in scopes were recorded
		granted   string
		wantAlive bool
	}{
		"signed in before groups was requested":        {signedIn: old, granted: "", wantAlive: false},
		"signed in with today's scopes, IdP drops one": {signedIn: now, granted: "openid profile email", wantAlive: true},
		"legacy row granted fewer scopes":              {granted: "openid profile email offline_access", wantAlive: false},
		"legacy row, IdP omits the granted scope":      {granted: "", wantAlive: true},
	} {
		t.Run(name, func(t *testing.T) {
			srv, _ := tokenServer(t, func(w http.ResponseWriter, _ string) {
				body := map[string]any{"access_token": "at", "token_type": "Bearer", "expires_in": 3600, "refresh_token": "rt-2"}
				if tc.granted != "" {
					body["scope"] = tc.granted
				}
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(body)
			})
			h, store, clk := sessionHandler(t)
			h.oauth2Config = oauth2.Config{ClientID: "poseidon", Scopes: tc.signedIn,
				Endpoint: oauth2.Endpoint{TokenURL: srv.URL, AuthStyle: oauth2.AuthStyleInParams}}
			h.config.GroupsClaim = "groups"
			var synced int
			h.SetRoleSync(func(context.Context, *User, []string) error { synced++; return nil })
			rec := signIn(t, h, &User{ID: "u-1", Sub: "s1", Email: "ana@example.com"}, "rt-1")
			if tc.signedIn == nil {
				bare, err := encrypt(h.refreshKey(), "rt-1")
				if err != nil {
					t.Fatal(err)
				}
				store.only(t).rt = bare
			}
			h.oauth2Config.Scopes = now
			clk.advance(DefaultSessionConfig.RevalidateInterval + time.Second)
			h.revalidateDue(context.Background())
			if _, alive := h.sessionUser(requestWith(rec)); alive != tc.wantAlive {
				t.Fatalf("session alive = %v, want %v", alive, tc.wantAlive)
			}
			if !tc.wantAlive && (len(store.rows) != 0 || synced != 0) {
				t.Fatalf("ended session kept %d rows and synced groups %d times", len(store.rows), synced)
			}
			if tc.wantAlive && tc.signedIn != nil {
				if s, err := h.unsealRefresh(store.only(t).rt); err != nil || !slices.Equal(s.Scopes, tc.signedIn) {
					t.Fatalf("re-sealed scopes = %v (%v), want the sign-in's %v", s.Scopes, err, tc.signedIn)
				}
			}
		})
	}
}

func unsignedJWT(t *testing.T, claims map[string]any) string {
	t.Helper()
	body, err := json.Marshal(claims)
	if err != nil {
		t.Fatal(err)
	}
	enc := base64.RawURLEncoding.EncodeToString
	return enc([]byte(`{"alg":"RS256","typ":"JWT"}`)) + "." + enc(body) + "." + enc([]byte("sig"))
}

// dexTokenServer redeems each refresh token once and answers a reused one as Dex does. The first
// redemption waits for release, so a second replica can try the same session meanwhile.
func dexTokenServer(t *testing.T, first string, release <-chan struct{}) (srv *httptest.Server, entered <-chan struct{}, redeemed func() []string) {
	t.Helper()
	var mu sync.Mutex
	valid := map[string]bool{first: true}
	var seen []string
	in := make(chan struct{})
	var once sync.Once
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		rt := r.Form.Get("refresh_token")
		once.Do(func() { close(in); <-release })
		mu.Lock()
		defer mu.Unlock()
		seen = append(seen, rt)
		if !valid[rt] {
			oauthError(w, "invalid_request")
			return
		}
		delete(valid, rt)
		next := fmt.Sprintf("rt-%d", len(seen)+1)
		valid[next] = true
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"access_token": "at", "token_type": "Bearer", "expires_in": 3600, "refresh_token": next})
	}))
	t.Cleanup(srv.Close)
	return srv, in, func() []string { mu.Lock(); defer mu.Unlock(); return append([]string(nil), seen...) }
}

func TestRevalidate_TwoReplicasRedeemEachTokenOnce(t *testing.T) {
	release := make(chan struct{})
	srv, entered, redeemed := dexTokenServer(t, "rt-1", release)
	a, store, clk := sessionHandler(t)
	b := &Handler{config: a.config, now: clk.now}
	b.SetSessionStore(store)
	for _, h := range []*Handler{a, b} {
		h.oauth2Config = oauth2.Config{ClientID: "poseidon", Endpoint: oauth2.Endpoint{TokenURL: srv.URL, AuthStyle: oauth2.AuthStyleInParams}}
	}
	rec := signIn(t, a, &User{Sub: "s1", Email: "ana@example.com"}, "rt-1")
	// Advance past RevalidateGrace so replica b must not prune the row while replica a holds its refresh lock.
	clk.advance(DefaultSessionConfig.RevalidateGrace + time.Minute)

	done := make(chan struct{})
	go func() { defer close(done); a.revalidateDue(context.Background()) }()
	<-entered
	b.revalidateDue(context.Background())
	close(release)
	<-done
	b.revalidateDue(context.Background())
	if got := redeemed(); len(got) != 1 {
		t.Fatalf("Dex saw %v while replica a held the session, want only a's [rt-1]", got)
	}

	clk.advance(DefaultSessionConfig.RevalidateInterval + time.Second)
	b.revalidateDue(context.Background())
	if got := redeemed(); len(got) != 2 || got[1] != "rt-2" {
		t.Fatalf("Dex saw %v, want replica b to redeem the token a stored: [rt-1 rt-2]", got)
	}
	if _, alive := b.sessionUser(requestWith(rec)); !alive {
		t.Fatal("the session ended although every token was redeemed once")
	}
}

func TestRefused(t *testing.T) {
	for code, want := range map[string]bool{"invalid_grant": true, "invalid_request": true, "access_denied": true, "server_error": false, "": false} {
		err := &oauth2.RetrieveError{ErrorCode: code}
		if got := refused(err); got != want {
			t.Errorf("refused(%q) = %v, want %v", code, got, want)
		}
	}
	if refused(&url.Error{Op: "Post", Err: context.DeadlineExceeded}) {
		t.Error("a network failure counted as a refusal")
	}
}

func TestRevalidate_BackoffSkipsStarvationAndCapsShift(t *testing.T) {
	srv, seen := tokenServer(t, func(w http.ResponseWriter, rt string) {
		if strings.HasPrefix(rt, "fail-") {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"access_token": "at", "token_type": "Bearer", "expires_in": 3600, "refresh_token": rt + "-next",
		})
	})
	h, store, clk := sessionHandler(t)
	h.oauth2Config = oauth2.Config{ClientID: "poseidon", Endpoint: oauth2.Endpoint{TokenURL: srv.URL, AuthStyle: oauth2.AuthStyleInParams}}

	// Fill a full batch with failing older sessions, plus one healthy newer session behind them.
	for i := range revalidateBatch {
		signIn(t, h, &User{Sub: fmt.Sprintf("f%d", i), Email: fmt.Sprintf("f%d@example.com", i)}, fmt.Sprintf("fail-%d", i))
	}
	clk.advance(time.Second)
	signIn(t, h, &User{Sub: "ok", Email: "ok@example.com"}, "good-1")

	clk.advance(DefaultSessionConfig.RevalidateInterval + time.Second)
	h.revalidateDue(context.Background())
	if len(h.refreshRetries) != revalidateBatch {
		t.Fatalf("refreshRetries = %d, want %d", len(h.refreshRetries), revalidateBatch)
	}
	// Next tick: failing sessions are in backoff and skipped in SQL, so good-1 is reached.
	clk.advance(10 * time.Second)
	h.revalidateDue(context.Background())
	if !slices.Contains(*seen, "good-1") {
		t.Fatal("healthy session was starved behind failing sessions in backoff")
	}
	// Backoff entries must survive while waiting so failure counts keep growing.
	if len(h.refreshRetries) != revalidateBatch {
		t.Fatalf("waiting refreshRetries dropped to %d, want %d", len(h.refreshRetries), revalidateBatch)
	}
	// Shift exponent must never overflow even after 40 consecutive failures.
	id := store.nextID - 1
	h.refreshRetries[id] = refreshRetry{failures: 40, at: clk.now().Add(-time.Second)}
	h.revalidateDue(context.Background())
	r := h.refreshRetries[id]
	if wait := r.at.Sub(clk.now()); wait != refreshBackoffMax {
		t.Fatalf("wait after 41 failures = %v, want %v", wait, refreshBackoffMax)
	}
}

func TestRevalidate_RecoversAfterOutageLongerThanGrace(t *testing.T) {
	srv, _ := tokenServer(t, func(w http.ResponseWriter, rt string) {
		if rt == "broken" {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"access_token": "at", "token_type": "Bearer", "expires_in": 3600, "refresh_token": "rt-fresh",
		})
	})
	h, store, clk := sessionHandler(t)
	h.oauth2Config = oauth2.Config{ClientID: "poseidon", Endpoint: oauth2.Endpoint{TokenURL: srv.URL, AuthStyle: oauth2.AuthStyleInParams}}
	healthy := signIn(t, h, &User{Sub: "ok", Email: "ok@example.com"}, "rt-1")
	signIn(t, h, &User{Sub: "bad", Email: "bad@example.com"}, "broken")

	// Leader/IdP gap exceeds RevalidateGrace; healthy session must refresh and survive, broken one is pruned.
	clk.advance(DefaultSessionConfig.RevalidateGrace + time.Minute)
	h.revalidateDue(context.Background())
	if _, alive := h.sessionUser(requestWith(healthy)); !alive {
		t.Fatal("healthy session was deleted instead of refreshed after outage longer than grace")
	}
	if len(store.rows) != 1 {
		t.Fatalf("rows left = %d, want 1 (broken past-grace session pruned)", len(store.rows))
	}
}

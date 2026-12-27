package auth

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"golang.org/x/oauth2"
)

// testHandler builds a Handler with no OIDC discovery — enough to drive the
// login/callback cookie mechanics, which is where the lockout lived.
func testHandler() *Handler {
	return &Handler{
		config: Config{
			ClientID:     "poseidon",
			RedirectURL:  "https://poseidon.example/auth/callback",
			CookieSecret: key32,
		},
		oauth2Config: oauth2.Config{
			ClientID:    "poseidon",
			Endpoint:    oauth2.Endpoint{AuthURL: "https://auth.example/connect/authorize"},
			RedirectURL: "https://poseidon.example/auth/callback",
		},
	}
}

// login drives HandleLogin as a top-level navigation and returns the response.
func login(t *testing.T, h *Handler, rd string) *httptest.ResponseRecorder {
	t.Helper()
	target := "/auth/login"
	if rd != "" {
		target += "?rd=" + rd
	}
	req := httptest.NewRequest(http.MethodGet, target, nil)
	req.Header.Set("Sec-Fetch-Mode", "navigate")
	rec := httptest.NewRecorder()
	h.HandleLogin(rec, req)
	return rec
}

// stateParam pulls the `state` query value out of the IdP redirect.
func stateParam(t *testing.T, rec *httptest.ResponseRecorder) string {
	t.Helper()
	loc, err := rec.Result().Location()
	if err != nil {
		t.Fatalf("no Location header: %v", err)
	}
	s := loc.Query().Get("state")
	if s == "" {
		t.Fatal("authorize URL carries no state")
	}
	return s
}

// TestRequireAuthAPI_Answers401JSON is the core of the lockout: a browser
// fetch() follows a 302 into the identity provider and dies there on CORS, so
// the JSON surface must refuse outright while navigations keep the login bounce.
func TestRequireAuthAPI_Answers401JSON(t *testing.T) {
	h := testHandler()
	nav := httptest.NewRecorder()
	h.RequireAuth(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {})).
		ServeHTTP(nav, httptest.NewRequest(http.MethodGet, "/board", nil))
	if got := nav.Header().Get("Location"); nav.Code != http.StatusFound || !strings.HasPrefix(got, "/auth/login?rd=") {
		t.Fatalf("navigation = %d %q, want a login bounce carrying rd", nav.Code, got)
	}

	rec := httptest.NewRecorder()
	h.RequireAuthAPI(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		t.Fatal("next must not run without a session cookie")
	})).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/chats", nil))

	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d, want 401 (302 is what stranded the SPA)", rec.Code)
	}
	if loc := rec.Header().Get("Location"); loc != "" {
		t.Fatalf("401 must not redirect, got Location: %q", loc)
	}
	var body map[string]string
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("non-JSON 401 body %q: %v", rec.Body.String(), err)
	}
	if body["error"] != "unauthenticated" {
		t.Fatalf("error = %q, want unauthenticated", body["error"])
	}
}

// TestHandleLogin_RefusesNonNavigation stops a background fetch from minting a
// flow-state cookie it can never complete — the write that used to clobber the
// human's real login attempt.
func TestHandleLogin_RefusesNonNavigation(t *testing.T) {
	h := testHandler()
	for _, mode := range []string{"cors", "same-origin", "no-cors"} {
		t.Run(mode, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "/auth/login", nil)
			req.Header.Set("Sec-Fetch-Mode", mode)
			rec := httptest.NewRecorder()
			h.HandleLogin(rec, req)

			if rec.Code != http.StatusUnauthorized {
				t.Fatalf("status = %d, want 401", rec.Code)
			}
			for _, c := range rec.Result().Cookies() {
				if strings.HasPrefix(c.Name, stateCookiePrefix) {
					t.Fatalf("a %s request minted a state cookie: %s", mode, c.Name)
				}
			}
		})
	}
}

// TestHandleLogin_ConcurrentFlowsDoNotClobber is the multi-tab case: a user
// locked out opens two tabs, and whichever finishes must still work.
func TestHandleLogin_ConcurrentFlowsDoNotClobber(t *testing.T) {
	h := testHandler()

	first := login(t, h, "")
	second := login(t, h, "")

	nameOf := func(rec *httptest.ResponseRecorder) string {
		t.Helper()
		for _, c := range rec.Result().Cookies() {
			if strings.HasPrefix(c.Name, stateCookiePrefix) {
				return c.Name
			}
		}
		t.Fatal("login set no flow-state cookie")
		return ""
	}
	if a, b := nameOf(first), nameOf(second); a == b {
		t.Fatalf("both tabs wrote the same cookie %q — the second overwrites the first", a)
	}

	// The first tab's callback must still verify against its own cookie even
	// though the second tab's cookie is also on the request.
	req := httptest.NewRequest(http.MethodGet, "/auth/callback?state="+stateParam(t, first), nil)
	for _, rec := range []*httptest.ResponseRecorder{first, second} {
		for _, c := range rec.Result().Cookies() {
			req.AddCookie(c)
		}
	}
	flowID, want := splitFlowState(req.URL.Query().Get("state"))
	fs, err := readStateCookie(req, key32, flowID)
	if err != nil {
		t.Fatalf("first tab's flow cookie is unreadable: %v", err)
	}
	if fs.State != want {
		t.Fatal("first tab's flow state was clobbered by the second tab")
	}
}

// TestSafeRedirect confines the post-login destination to Poseidon and to vessels the user may open.
func TestSafeRedirect(t *testing.T) {
	h := &Handler{config: Config{DashboardURL: "https://poseidon.example", SessionBaseDomain: "poseidon.example"}}
	h.SetVesselGate(func(_ context.Context, _, vessel, _ string) (bool, error) {
		return vessel != "session-stranger", nil
	})
	h.SetModuleHosts(func(host string) bool { return host == "files.example.org" })
	for _, tc := range []struct{ in, want string }{
		// Local paths pass through.
		{"/board", "/board"},
		{"/chat/abc?x=1#y", "/chat/abc?x=1#y"},
		{"", "/"},
		// A session or module host starts its own handoff first.
		{"https://session-abc.poseidon.example/", "https://session-abc.poseidon.example/__poseidon/auth?rd=%2F"},
		{"https://poseidon.example/board", "https://poseidon.example/board"},
		{"https://web.session-abc.poseidon.example/x", "https://web.session-abc.poseidon.example/__poseidon/auth?rd=%2Fx"},
		{"https://dump.poseidon.example/a.html", "https://dump.poseidon.example/__poseidon/auth?rd=%2Fa.html"},
		{"https://files.example.org/a.html", "https://files.example.org/__poseidon/auth?rd=%2Fa.html"},
		// A vessel the vessel gate refuses the user is not.
		{"https://session-stranger.poseidon.example/", "/"},
		{"https://web.session-stranger.poseidon.example/", "/"},
		// Everything off-origin is not.
		{"https://evil.example/steal", "/"},
		{"https://notposeidon.example/steal", "/"},
		{"https://other.example/x", "/"},
		{"https://poseidon.example.evil.test/steal", "/"},
		{"http://session-abc.poseidon.example/", "/"},
		{"https://session-abc.poseidon.example:9999/", "/"},
		{"https://poseidon.example:9999/board", "/"},
		{"//evil.example/steal", "/"},
		{`/\evil.example`, "/"},
		{"javascript:alert(1)", "/"},
	} {
		if got := h.postLoginRedirect(context.Background(), "ana@example.com", tc.in); got != tc.want {
			t.Errorf("postLoginRedirect(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

// TestLoginError_OffersAWayBack is the UX half of "no way to relog in": a dead
// end in the flow must clear the wreckage and hand back a link.
func TestLoginError_OffersAWayBack(t *testing.T) {
	h := testHandler()
	req := httptest.NewRequest(http.MethodGet, "/auth/callback?state=stale", nil)
	req.AddCookie(&http.Cookie{Name: stateCookiePrefix + "old", Value: "junk"})
	req.AddCookie(&http.Cookie{Name: stateCookiePrefix + "other", Value: "junk"})
	req.AddCookie(&http.Cookie{Name: sessionCookieName, Value: "keep"})
	rec := httptest.NewRecorder()

	h.loginError(rec, req, http.StatusBadRequest, "Your login attempt expired.")

	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), `href="/auth/login"`) {
		t.Fatalf("error page has no way back in:\n%s", rec.Body.String())
	}
	cleared := map[string]bool{}
	for _, c := range rec.Result().Cookies() {
		cleared[c.Name] = c.MaxAge == -1
	}
	if !cleared[stateCookiePrefix+"old"] || !cleared[stateCookiePrefix+"other"] {
		t.Fatalf("a flow cookie survived the sweep — the retry trips over it again: %v", cleared)
	}
	if _, touched := cleared[sessionCookieName]; touched {
		t.Fatal("the sweep must not touch the session cookie")
	}
}

func TestCallback_AccessDeniedShowsNoAccessPage(t *testing.T) {
	h := testHandler()
	req := httptest.NewRequest(http.MethodGet,
		"/auth/callback?error=access_denied&error_description=The+customer+is+not+granted+access+to+this+application.&state=x", nil)
	req.AddCookie(&http.Cookie{Name: stateCookiePrefix + "old", Value: "junk"})
	rec := httptest.NewRecorder()

	h.HandleCallback(rec, req)

	body := rec.Body.String()
	if rec.Code != http.StatusForbidden {
		t.Fatalf("status = %d", rec.Code)
	}
	for _, want := range []string{"have access to Poseidon", `href="/auth/login"`, `action="/auth/logout"`} {
		if !strings.Contains(body, want) {
			t.Fatalf("no-access page lacks %q:\n%s", want, body)
		}
	}
	var swept bool
	for _, c := range rec.Result().Cookies() {
		swept = swept || (c.Name == stateCookiePrefix+"old" && c.MaxAge == -1)
	}
	if !swept {
		t.Fatal("the refused flow's cookie survived")
	}

	// Any other provider error shows its description escaped.
	req = httptest.NewRequest(http.MethodGet,
		"/auth/callback?error=server_error&error_description=%3Cscript%3Ealert(1)%3C%2Fscript%3E", nil)
	rec = httptest.NewRecorder()
	h.HandleCallback(rec, req)
	body = rec.Body.String()
	if rec.Code != http.StatusForbidden || !strings.Contains(body, `href="/auth/login"`) || strings.Contains(body, "<script>") {
		t.Fatalf("server_error page = %d:\n%s", rec.Code, body)
	}
}

// TestCallback_RedeemsEachCodeOnce: the IdP revokes the user's whole grant on a second
// redemption, so a reload of a callback that failed after the exchange must not reach it.
func TestCallback_RedeemsEachCodeOnce(t *testing.T) {
	var redeemed int
	idp := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		redeemed++
		http.Error(w, `{"error":"server_error"}`, http.StatusInternalServerError)
	}))
	defer idp.Close()
	h := testHandler()
	h.oauth2Config.Endpoint.TokenURL = idp.URL
	h.oauth2Config.Endpoint.AuthStyle = oauth2.AuthStyleInParams

	start := login(t, h, "")
	callback := "/auth/callback?code=c&state=" + stateParam(t, start)
	jar := map[string]*http.Cookie{}
	for _, c := range start.Result().Cookies() {
		jar[c.Name] = c
	}
	for range 2 {
		req := httptest.NewRequest(http.MethodGet, callback, nil)
		for _, c := range jar {
			req.AddCookie(c)
		}
		rec := httptest.NewRecorder()
		h.HandleCallback(rec, req)
		if !strings.Contains(rec.Body.String(), `href="/auth/login"`) {
			t.Fatalf("callback %d offers no fresh sign-in:\n%s", rec.Code, rec.Body.String())
		}
		for _, c := range rec.Result().Cookies() {
			if c.MaxAge < 0 {
				delete(jar, c.Name)
			}
		}
	}
	if redeemed != 1 {
		t.Fatalf("the code reached the token endpoint %d times", redeemed)
	}
}

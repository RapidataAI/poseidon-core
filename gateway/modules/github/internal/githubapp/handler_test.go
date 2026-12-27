package githubapp

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
)

// saved records what a completed flow handed the credential store.
type saved struct {
	userID string
	acct   Account
	tok    Token
	calls  int
	err    error
}

func testHandler(t *testing.T, gh http.HandlerFunc) (*Handler, *saved) {
	t.Helper()
	client, _ := testClient(t, gh)
	rec := &saved{}
	h := NewHandler(client,
		func(_ context.Context, userID string, acct Account, tok Token) error {
			rec.calls++
			rec.userID, rec.acct, rec.tok = userID, acct, tok
			return rec.err
		},
		func(context.Context, string) (Account, error) { return Account{ID: 42, Login: "Octocat"}, nil },
	)
	return h, rec
}

func authed(r *http.Request, userID string) *http.Request {
	return r.WithContext(moduleapi.WithViewer(r.Context(), moduleapi.Viewer{UserID: userID, Email: "ada@example.com"}))
}

func TestHandleAuthorizeRedirectsToGitHub(t *testing.T) {
	h, _ := testHandler(t, func(http.ResponseWriter, *http.Request) {})
	h.client.cfg.AuthorizeURL = "https://github.com/login/oauth/authorize"

	w := httptest.NewRecorder()
	h.HandleAuthorize(w, authed(httptest.NewRequest(http.MethodGet, "/authorize", nil), "auth0|ada"))

	if w.Code != http.StatusFound {
		t.Fatalf("status = %d; want 302", w.Code)
	}
	loc, err := url.Parse(w.Header().Get("Location"))
	if err != nil {
		t.Fatalf("parse Location: %v", err)
	}
	if loc.Host != "github.com" {
		t.Errorf("redirected to %q; want github.com", loc.Host)
	}
	if err := verifyState(testSecret, "auth0|ada", loc.Query().Get("state"), h.now()); err != nil {
		t.Errorf("minted state does not verify for the caller: %v", err)
	}
	// A GitHub App's permissions live on the installation; a scope here invites a mismatch.
	if _, ok := loc.Query()["scope"]; ok {
		t.Error("authorize URL requested a scope")
	}
}

func TestHandleAuthorizeRefusesAnonymous(t *testing.T) {
	h, _ := testHandler(t, func(http.ResponseWriter, *http.Request) {})

	w := httptest.NewRecorder()
	h.HandleAuthorize(w, httptest.NewRequest(http.MethodGet, "/authorize", nil))

	if w.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d; want 401", w.Code)
	}
}

// The happy path: state verifies, the code is exchanged, the login is resolved
// and the grant is stored against the signed-in user.
func TestHandleCallbackStoresGrant(t *testing.T) {
	h, rec := testHandler(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if strings.Contains(r.URL.Path, "installations") {
			if got := r.Header.Get("Authorization"); got != "Bearer ghu_a" {
				t.Errorf("installations auth header = %q; want the user token", got)
			}
			_, _ = w.Write([]byte(`{"total_count":1}`))
			return
		}
		_, _ = w.Write([]byte(`{"access_token":"ghu_a","refresh_token":"ghr_a","expires_in":28800}`))
	})
	state, err := mintState(testSecret, "auth0|ada", h.now())
	if err != nil {
		t.Fatalf("mintState: %v", err)
	}

	w := httptest.NewRecorder()
	h.HandleCallback(w, authed(httptest.NewRequest(http.MethodGet,
		"/callback?code=c&state="+url.QueryEscape(state), nil), "auth0|ada"))

	if w.Code != http.StatusFound {
		t.Fatalf("status = %d; want 302", w.Code)
	}
	if got := w.Header().Get("Location"); got != settledPath+"?github="+outcomeConnected {
		t.Errorf("Location = %q; want the connected outcome", got)
	}
	if rec.calls != 1 {
		t.Fatalf("save calls = %d; want 1", rec.calls)
	}
	if rec.userID != "auth0|ada" || rec.acct != (Account{ID: 42, Login: "Octocat"}) {
		t.Errorf("saved %+v; want the signed-in user and the resolved account", rec)
	}
	if rec.tok.AccessToken != "ghu_a" || rec.tok.RefreshToken != "ghr_a" {
		t.Errorf("saved tokens = %q/%q", rec.tok.AccessToken, rec.tok.RefreshToken)
	}
}

// A token with no installation behind it is stored but reported separately:
// every PR-open would otherwise fall back to the bot with no explanation.
func TestHandleCallbackReportsMissingInstallation(t *testing.T) {
	h, rec := testHandler(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if strings.Contains(r.URL.Path, "installations") {
			_, _ = w.Write([]byte(`{"total_count":0}`))
			return
		}
		_, _ = w.Write([]byte(`{"access_token":"ghu_a","expires_in":28800}`))
	})
	h.client.cfg.Slug = "poseidon-bot"
	state, err := mintState(testSecret, "auth0|ada", h.now())
	if err != nil {
		t.Fatalf("mintState: %v", err)
	}

	w := httptest.NewRecorder()
	h.HandleCallback(w, authed(httptest.NewRequest(http.MethodGet,
		"/callback?code=c&state="+url.QueryEscape(state), nil), "auth0|ada"))

	if rec.calls != 1 {
		t.Fatalf("save calls = %d; want the grant stored anyway", rec.calls)
	}
	loc := w.Header().Get("Location")
	if !strings.Contains(loc, "github="+outcomeNoInstallation) {
		t.Errorf("Location = %q; want the no-installation outcome", loc)
	}
	if !strings.Contains(loc, url.QueryEscape("https://github.com/apps/poseidon-bot/installations/new")) {
		t.Errorf("Location = %q; want the install link", loc)
	}
}

// A state minted for someone else must not deposit a grant in the caller's
// slot, and nothing is stored when it fails to verify.
func TestHandleCallbackRejectsForeignState(t *testing.T) {
	exchanged := false
	h, rec := testHandler(t, func(w http.ResponseWriter, _ *http.Request) {
		exchanged = true
		_, _ = w.Write([]byte(`{"access_token":"ghu_a"}`))
	})
	state, err := mintState(testSecret, "auth0|mallory", h.now())
	if err != nil {
		t.Fatalf("mintState: %v", err)
	}

	w := httptest.NewRecorder()
	h.HandleCallback(w, authed(httptest.NewRequest(http.MethodGet,
		"/callback?code=c&state="+url.QueryEscape(state), nil), "auth0|ada"))

	if exchanged {
		t.Error("exchanged a code for an unverified state")
	}
	if rec.calls != 0 {
		t.Error("stored a grant for an unverified state")
	}
	if got := w.Header().Get("Location"); got != settledPath+"?github="+outcomeFailed {
		t.Errorf("Location = %q; want the failed outcome", got)
	}
}

func TestHandleCallbackRefusesUnresolvedLogin(t *testing.T) {
	cases := map[string]LoginFunc{
		"login lookup error": func(context.Context, string) (Account, error) { return Account{}, errors.New("api down") },
		"empty login":        func(context.Context, string) (Account, error) { return Account{ID: 42, Login: "   "}, nil },
		"no account id":      func(context.Context, string) (Account, error) { return Account{Login: "Octocat"}, nil },
		"nil login resolver": nil,
	}
	for name, fn := range cases {
		t.Run(name, func(t *testing.T) {
			h, rec := testHandler(t, func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"access_token":"ghu_a","refresh_token":"ghr_a","expires_in":28800}`))
			})
			h.login = fn
			state, err := mintState(testSecret, "auth0|ada", h.now())
			if err != nil {
				t.Fatalf("mintState: %v", err)
			}
			w := httptest.NewRecorder()
			h.HandleCallback(w, authed(httptest.NewRequest(http.MethodGet,
				"/callback?code=c&state="+url.QueryEscape(state), nil), "auth0|ada"))
			if rec.calls != 0 {
				t.Fatalf("save calls = %d; want 0 when login is unresolved", rec.calls)
			}
			if got := w.Header().Get("Location"); got != settledPath+"?github="+outcomeFailed {
				t.Errorf("Location = %q; want failed", got)
			}
		})
	}
}

func TestHandleCallbackHandlesDecline(t *testing.T) {
	h, rec := testHandler(t, func(http.ResponseWriter, *http.Request) {
		t.Error("called GitHub after the user declined")
	})

	w := httptest.NewRecorder()
	h.HandleCallback(w, authed(httptest.NewRequest(http.MethodGet,
		"/callback?error=access_denied", nil), "auth0|ada"))

	if rec.calls != 0 {
		t.Error("stored a grant for a declined authorization")
	}
	if got := w.Header().Get("Location"); got != settledPath+"?github="+outcomeFailed {
		t.Errorf("Location = %q; want the failed outcome", got)
	}
}

// A link core refuses settles with its own outcome, so Settings can say why.
func TestHandleCallbackReportsARefusedLink(t *testing.T) {
	for _, tc := range []struct {
		name    string
		err     error
		outcome string
	}{
		{"an account another person linked", moduleapi.ErrAccountTaken, outcomeTaken},
		{"a second account of the person's own", moduleapi.ErrAccountKindLinked, outcomeOtherLinked},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, rec := testHandler(t, func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"access_token":"ghu_a","refresh_token":"ghr_a","expires_in":28800}`))
			})
			rec.err = tc.err
			state, err := mintState(testSecret, "auth0|ada", h.now())
			if err != nil {
				t.Fatalf("mintState: %v", err)
			}
			w := httptest.NewRecorder()
			h.HandleCallback(w, authed(httptest.NewRequest(http.MethodGet,
				"/callback?code=c&state="+url.QueryEscape(state), nil), "auth0|ada"))
			if got := w.Header().Get("Location"); got != settledPath+"?github="+tc.outcome {
				t.Errorf("Location = %q; want the %s outcome", got, tc.outcome)
			}
		})
	}
}

// A browser that drops the callback mid-flight (another navigation, a closed tab) must not
// leave the link half-made: the exchange, save and installation check finish without it.
func TestHandleCallbackFinishesAfterTheBrowserLeaves(t *testing.T) {
	h, rec := testHandler(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if strings.Contains(r.URL.Path, "installations") {
			_, _ = w.Write([]byte(`{"total_count":1}`))
			return
		}
		_, _ = w.Write([]byte(`{"access_token":"ghu_a","refresh_token":"ghr_a","expires_in":28800}`))
	})
	ctx, leave := context.WithCancel(context.Background())
	h.login = func(context.Context, string) (Account, error) {
		leave()
		return Account{ID: 42, Login: "Octocat"}, nil
	}
	var saveErr error
	save := h.save
	h.save = func(ctx context.Context, userID string, acct Account, tok Token) error {
		saveErr = ctx.Err()
		return save(ctx, userID, acct, tok)
	}
	state, err := mintState(testSecret, "auth0|ada", h.now())
	if err != nil {
		t.Fatalf("mintState: %v", err)
	}

	w := httptest.NewRecorder()
	h.HandleCallback(w, authed(httptest.NewRequestWithContext(ctx, http.MethodGet,
		"/callback?code=c&state="+url.QueryEscape(state), nil), "auth0|ada"))

	if rec.calls != 1 || saveErr != nil {
		t.Fatalf("save calls = %d with ctx error %v; want one save on a live context", rec.calls, saveErr)
	}
	if got := w.Header().Get("Location"); got != settledPath+"?github="+outcomeConnected {
		t.Errorf("Location = %q; want connected, the installation check included", got)
	}
}

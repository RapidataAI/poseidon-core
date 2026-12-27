package auth

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"net/http"
	"net/url"
)

type contextKey int

const userContextKey contextKey = iota

// WithUser returns a copy of ctx that carries user as the authenticated
// principal — i.e. what UserFromContext will return. Exposed for tests that
// drive handlers directly without going through the OIDC cookie flow.
func WithUser(ctx context.Context, user *User) context.Context {
	return context.WithValue(ctx, userContextKey, user)
}

// AuthenticatedUser reports the user carried by a valid session cookie on r, or on a module's
// own host by that host's cookie; (nil, false) when the request is unauthenticated. Unlike
// RequireAuth it makes no redirect — callers that need to gate a request on their own terms
// (e.g. the file-dump serving handler, which bounces to an absolute return URL
// across subdomains) use this to decide.
func (h *Handler) AuthenticatedUser(r *http.Request) (*User, bool) {
	if u, ok := h.sessionUser(r); ok {
		return u, true
	}
	// A vessel host's cookie stays there: an sso: false app sees its own tickets and could spend one.
	if !h.servedModuleHost(r.Host) {
		return nil, false
	}
	return h.hostUser(r, r.Host)
}

// DerivedKey is a 32-byte key for purpose, derived from the cookie secret so every replica
// agrees on it without the cookie key itself ever leaving this package.
func (h *Handler) DerivedKey(purpose string) []byte {
	m := hmac.New(sha256.New, h.config.CookieSecret)
	m.Write([]byte("poseidon derived key: " + purpose))
	return m.Sum(nil)
}

// RequireAuthAPI is the JSON surface's counterpart to RequireAuth: an
// unauthenticated request gets 401 JSON instead of a 302 to the login page.
//
// The 302 form is actively harmful to a browser fetch(). fetch follows a
// same-origin redirect transparently, so a polling XHR ends up calling
// /auth/login — which mints a fresh OIDC flow-state cookie, clobbering the one
// the human's real login tab is holding — and then dies on the cross-origin
// hop to the identity provider with an opaque CORS TypeError the SPA can't
// distinguish from "the gateway is down". The result is a dashboard that
// renders but does nothing, and a login that can never complete while it is
// open. A 401 lets the client bounce the *document* to the login page, which
// is the only kind of navigation that can finish the flow.
func (h *Handler) RequireAuthAPI(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		user, ok := h.activeSessionUser(w, r)
		if !ok {
			WriteUnauthorized(w)
			return
		}
		ctx := context.WithValue(r.Context(), userContextKey, user)
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

// WriteUnauthorized answers with the 401 JSON body the dashboard's fetch
// wrapper branches on to send the user to /auth/login.
func WriteUnauthorized(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusUnauthorized)
	_, _ = w.Write([]byte(`{"error":"unauthenticated","login_url":"/auth/login"}` + "\n"))
}

// RequireAuth returns middleware that checks for a valid auth cookie.
// Authenticated requests proceed with the User in the context.
// Unauthenticated requests are redirected to the login page.
func (h *Handler) RequireAuth(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		user, ok := h.activeSessionUser(w, r)
		if !ok {
			// Redirect to login with the current URL as the return destination
			loginURL := "/auth/login?rd=" + url.QueryEscape(r.URL.RequestURI())
			http.Redirect(w, r, loginURL, http.StatusFound)
			return
		}

		// Store user in context for downstream handlers
		ctx := context.WithValue(r.Context(), userContextKey, user)
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

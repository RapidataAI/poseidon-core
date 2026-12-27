package auth

import (
	"context"
	"encoding/hex"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/RapidataAI/poseidon-core/pkg/hostutil"
)

// The session cookie stays on the dashboard host. Every other Poseidon host (a vessel's terminal,
// editor and SSO exposures, a module's own host) gets a host cookie of its own: the host leaves a
// binding cookie on the browser, /auth/login on the dashboard hands a signed-in person a ticket
// naming that binding, and the host spends it at HandoffPath only from the browser holding it.

const (
	// HandoffPath is where a host spends its ticket: HandleVerify answers it on vessel hosts and
	// ServeHandoff on module hosts, so it never reaches what sits behind the host.
	HandoffPath = "/__poseidon/auth"

	hostCookieBase    = "poseidon_host"
	bindCookiePrefix  = "poseidon_bind_"
	bindTTL           = 5 * time.Minute
	ticketTTL         = 30 * time.Second
	ticketPurpose     = "host ticket"
	hostCookiePurpose = "host cookie"
)

// hostTicket lets one host, once and briefly, set a host cookie for a session.
type hostTicket struct {
	Session int64  `json:"s"`
	Host    string `json:"h"`
	Path    string `json:"p"`
	Nonce   string `json:"n"`
	Bind    string `json:"b"`
	Exp     int64  `json:"e"`
}

// hostCookie names a session by id, for one host; the session row decides whether it still signs in.
type hostCookie struct {
	Session int64  `json:"s"`
	Host    string `json:"h"`
}

func bareHost(host string) string {
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	return strings.ToLower(strings.TrimSuffix(host, "."))
}

func (h *Handler) dashboardHost() string {
	return strings.ToLower(hostutil.Hostname(h.config.DashboardURL))
}

// onDashboard reports whether r reached the dashboard host; true when none is configured.
func (h *Handler) onDashboard(r *http.Request) bool {
	d := h.dashboardHost()
	return d == "" || bareHost(r.Host) == d
}

func (h *Handler) dashboardBase() string {
	if h.config.DashboardURL != "" {
		return h.config.DashboardURL
	}
	return h.sessionScheme() + "://" + h.sessionBase()
}

// startHandoff sends the browser from host to the dashboard for a ticket back to rd, leaving a
// binding cookie on host: a ticket minted for another browser finds no binding there.
func (h *Handler) startHandoff(w http.ResponseWriter, r *http.Request, rd string) {
	bind := h.heldBind(r)
	if bind == "" {
		var err error
		if bind, err = randomHex(16); err != nil {
			http.Error(w, "internal error", http.StatusInternalServerError)
			return
		}
	}
	http.SetCookie(w, &http.Cookie{
		Name: h.cookieName(scriptProofPrefix, bindCookiePrefix+bind), Value: "1", Path: "/", MaxAge: int(bindTTL.Seconds()),
		HttpOnly: true, Secure: !h.config.InsecureCookie, SameSite: http.SameSiteLaxMode,
	})
	w.Header().Set("Cache-Control", "no-store")
	http.Redirect(w, r, h.dashboardBase()+"/auth/login?"+url.Values{"rd": {rd}, "b": {bind}}.Encode(), http.StatusFound)
}

// SetModuleHosts tells the handoff which hosts a module serves whole (moduleapi.HostRoutes).
func (h *Handler) SetModuleHosts(serves func(host string) bool) { h.moduleHost = serves }

// servedModuleHost reports whether a module serves host whole, so the gateway itself answers it.
func (h *Handler) servedModuleHost(host string) bool {
	return h.moduleHost != nil && h.moduleHost(bareHost(host))
}

// handoffHost reports whether host is another Poseidon host that needs a ticket: one under the
// session base, or a module's own.
func (h *Handler) handoffHost(host string) bool {
	host = bareHost(host)
	if host == "" || host == h.dashboardHost() {
		return false
	}
	_, ok := hostutil.SessionSite(host, h.sessionBase())
	return ok || (h.moduleHost != nil && h.moduleHost(host))
}

// mayOpen reports whether the vessel gate lets userID onto host; a host naming no vessel passes.
func (h *Handler) mayOpen(ctx context.Context, userID, host string) bool {
	vessel, ok := hostutil.SessionVessel(host, h.sessionBase())
	if !ok || h.vesselGate == nil {
		return true
	}
	allowed, err := h.vesselGate(ctx, userID, vessel, hostutil.SessionExposure(host, h.sessionBase()))
	if err != nil {
		slog.WarnContext(ctx, "host handoff: vessel access check failed", "vessel", vessel, "err", err)
	}
	return err == nil && allowed
}

// handOff answers /auth/login?rd=<another Poseidon host>&b=<binding> for a signed-in person with
// a redirect carrying that host's ticket; without a binding it first sends them to the host for one.
// False when it wrote nothing: rd stays on the dashboard, or nobody is signed in.
func (h *Handler) handOff(w http.ResponseWriter, r *http.Request) bool {
	rd, err := url.Parse(h.safeRedirect(r.URL.Query().Get("rd")))
	if err != nil || !rd.IsAbs() || !h.handoffHost(rd.Host) {
		return false
	}
	s, _, ok := h.lookup(r)
	if !ok {
		return false
	}
	host := bareHost(rd.Host)
	if !h.mayOpen(r.Context(), s.User.ID, host) {
		http.Redirect(w, r, "/", http.StatusFound)
		return true
	}
	w.Header().Set("Cache-Control", "no-store")
	bind := r.URL.Query().Get("b")
	if !validBind(bind) {
		http.Redirect(w, r, h.sessionScheme()+"://"+rd.Host+HandoffPath+"?"+url.Values{"rd": {rd.RequestURI()}}.Encode(), http.StatusFound)
		return true
	}
	nonce, err := randomHex(16)
	if err != nil {
		http.Error(w, "internal error", http.StatusInternalServerError)
		return true
	}
	t, err := encrypt(h.DerivedKey(ticketPurpose), hostTicket{
		Session: s.ID, Host: host, Path: rd.RequestURI(), Nonce: nonce, Bind: bind, Exp: h.clock().Add(ticketTTL).Unix(),
	})
	if err != nil {
		http.Error(w, "internal error", http.StatusInternalServerError)
		return true
	}
	http.Redirect(w, r, h.sessionScheme()+"://"+rd.Host+HandoffPath+"?"+url.Values{"t": {t}}.Encode(), http.StatusFound)
	return true
}

// heldBind is a binding r's browser already holds, so a polling tab reuses one instead of
// piling up a cookie per request.
func (h *Handler) heldBind(r *http.Request) string {
	prefix := h.cookieName(scriptProofPrefix, bindCookiePrefix)
	for _, c := range r.Cookies() {
		if b, ok := strings.CutPrefix(c.Name, prefix); ok && validBind(b) {
			return b
		}
	}
	return ""
}

// validBind reports whether b has the shape startHandoff mints, so it can name a cookie.
func validBind(b string) bool {
	if len(b) != 32 {
		return false
	}
	_, err := hex.DecodeString(b)
	return err == nil
}

// spendTicket answers HandoffPath on host: a valid, unspent ticket for host, spent by the browser
// holding its binding, sets the host cookie and returns to the page it was minted for; any other
// request starts over through startHandoff.
func (h *Handler) spendTicket(w http.ResponseWriter, r *http.Request, host string, query url.Values) {
	host = bareHost(host)
	w.Header().Set("Cache-Control", "no-store")
	var t hostTicket
	sealed := decrypt(h.DerivedKey(ticketPurpose), query.Get("t"), &t) == nil && t.Host == host
	retry := func() {
		back := query.Get("rd")
		if sealed {
			back = t.Path
		}
		h.startHandoff(w, r, h.sessionScheme()+"://"+host+localPath(back))
	}
	now := h.clock()
	if !sealed || now.Unix() > t.Exp || t.Nonce == "" || !validBind(t.Bind) || h.sessions == nil {
		retry()
		return
	}
	bindName := h.cookieName(scriptProofPrefix, bindCookiePrefix+t.Bind)
	if _, err := r.Cookie(bindName); err != nil {
		retry()
		return
	}
	// Kept a minute past expiry, so a database clock ahead of this one cannot reopen the nonce.
	fresh, err := h.sessions.SpendTicket(r.Context(), t.Nonce, time.Unix(t.Exp, 0).Add(time.Minute))
	if err != nil {
		slog.ErrorContext(r.Context(), "host handoff: spending ticket failed", "host", host, "error", err)
		http.Error(w, "sign-in is unavailable, try again shortly", http.StatusServiceUnavailable)
		return
	}
	s, live := h.sessionByID(r.Context(), t.Session)
	if !fresh || !live {
		retry()
		return
	}
	value, err := encrypt(h.DerivedKey(hostCookiePurpose), hostCookie{Session: s.ID, Host: host})
	if err != nil {
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	http.SetCookie(w, &http.Cookie{
		Name:     h.cookieName(hostPrefix, hostCookieBase),
		Value:    value,
		Path:     "/",
		MaxAge:   int(s.ExpiresAt.Sub(now).Seconds()),
		HttpOnly: true,
		Secure:   !h.config.InsecureCookie,
		// Lax whatever the session's setting: a Strict cookie is withheld at the end of a redirect
		// chain that started on another site, and the handoff would start over forever.
		SameSite: http.SameSiteLaxMode,
	})
	http.SetCookie(w, &http.Cookie{Name: bindName, Path: "/", MaxAge: -1, HttpOnly: true, Secure: !h.config.InsecureCookie})
	http.Redirect(w, r, localPath(t.Path), http.StatusFound)
}

// localPath is p when it is a path on the same host, else "/".
func localPath(p string) string {
	if !strings.HasPrefix(p, "/") || strings.HasPrefix(p, "//") || strings.HasPrefix(p, `/\`) {
		return "/"
	}
	return p
}

// hostUser is the person whose live session r's host cookie names for host.
func (h *Handler) hostUser(r *http.Request, host string) (*User, bool) {
	cookies := r.CookiesNamed(h.cookieName(hostPrefix, hostCookieBase))
	if len(cookies) != 1 {
		return nil, false
	}
	var c hostCookie
	if err := decrypt(h.DerivedKey(hostCookiePurpose), cookies[0].Value, &c); err != nil || c.Host != bareHost(host) {
		return nil, false
	}
	s, ok := h.sessionByID(r.Context(), c.Session)
	if !ok {
		return nil, false
	}
	u := s.User
	return &u, true
}

// ServeHandoff answers HandoffPath on the module hosts the gateway serves itself, before next sees it.
func (h *Handler) ServeHandoff(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == HandoffPath && h.servedModuleHost(r.Host) {
			h.spendTicket(w, r, r.Host, r.URL.Query())
			return
		}
		next.ServeHTTP(w, r)
	})
}

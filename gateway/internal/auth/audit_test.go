package auth

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/RapidataAI/poseidon-core/internal/podauth"
	"github.com/RapidataAI/poseidon-core/pkg/accessaudit"
)

func TestBrowserAccess(t *testing.T) {
	const base = "poseidon.example"
	tests := []struct {
		url, vessel, channel string
	}{
		{"https://session-abc.poseidon.example/ws", "session-abc", accessaudit.ChannelTTYD},
		{"https://session-abc.poseidon.example/ws?arg=chat-1f", "session-abc", accessaudit.ChannelTTYD},
		{"https://code.session-abc.poseidon.example/stable-1?reconnectionToken=t&reconnection=false", "session-abc", accessaudit.ChannelVSCode},
		{"https://session-abc.poseidon.example/", "", ""},
		{"https://session-abc.poseidon.example/token", "", ""},
		{"https://code.session-abc.poseidon.example/static/main.js", "", ""},
		{"https://code.session-abc.poseidon.example/?reconnectionToken=t&reconnection=true", "", ""},
		{"https://api.session-abc.poseidon.example/ws", "", ""},
		{"https://elsewhere.example/ws", "", ""},
	}
	for _, tt := range tests {
		u, _ := url.Parse(tt.url)
		v, ch, ok := browserAccess(u, base)
		if ok != (tt.vessel != "") || v != tt.vessel || ch != tt.channel {
			t.Errorf("browserAccess(%q) = %q, %q, %v; want %q, %q", tt.url, v, ch, ok, tt.vessel, tt.channel)
		}
	}
	if v, ch, ok := browserAccess(nil, base); ok || v != "" || ch != "" {
		t.Errorf("browserAccess(nil) = %q, %q, %v; want empty, false", v, ch, ok)
	}
}

func TestHandleVerifyAuditsSessionOpen(t *testing.T) {
	secret := []byte("0123456789abcdef0123456789abcdef")
	var buf bytes.Buffer
	h := &Handler{
		config:   Config{CookieSecret: secret, DashboardURL: "https://poseidon.example", SessionBaseDomain: "poseidon.example"},
		auditLog: slog.New(slog.NewJSONHandler(&buf, nil)),
	}
	h.SetSessionStore(newMemSessions())
	key := []byte("vessel-token")
	h.SetPodKey(func(_ context.Context, vessel string) ([]byte, error) {
		if vessel != "session-abc" {
			return nil, nil
		}
		return key, nil
	})
	rec := signIn(t, h, &User{Sub: "1", Email: "Riley@Example.com"}, "rt")
	var lastID, lastPodAuth string
	verify := func(host, path string) {
		req := httptest.NewRequest(http.MethodGet, VerifyPathPrefix+strings.TrimPrefix(path, "/"), nil)
		req.Host = host
		req.AddCookie(hostCookieFrom(t, h, rec, host))
		req.Header.Set("X-Forwarded-For", "203.0.113.66, 198.51.100.4")
		req.Header.Set("X-Envoy-External-Address", "203.0.113.66")
		w := httptest.NewRecorder()
		h.HandleVerify(w, req)
		if w.Code != http.StatusOK {
			t.Fatalf("verify %s%s = %d", host, path, w.Code)
		}
		lastID = w.Header().Get(HeaderAccessID)
		lastPodAuth = w.Header().Get(podauth.Header)
	}
	verify("session-nokey.poseidon.example", "/ws") // the pod will refuse it: no access.start
	verify("session-abc.poseidon.example", "/index.html")
	verify("session-abc.poseidon.example", "/ws")

	var line map[string]any
	if err := json.Unmarshal(bytes.TrimSpace(buf.Bytes()), &line); err != nil {
		t.Fatalf("want exactly one audit line, got %q: %v", buf.String(), err)
	}
	want := map[string]string{
		"logger": accessaudit.LoggerName, "event": accessaudit.EventStart, "user": "riley@example.com",
		"vessel": "session-abc", "src_ip": "198.51.100.4", "channel": accessaudit.ChannelTTYD,
	}
	for k, v := range want {
		if line[k] != v {
			t.Errorf("%s = %v, want %s", k, line[k], v)
		}
	}
	if id, _ := line["access_id"].(string); len(id) != 36 || id != lastID {
		t.Errorf("access_id = %q, want a UUID equal to the %s header %q", id, HeaderAccessID, lastID)
	}
	if !podauth.Valid(key, lastPodAuth, "session-abc", lastID, time.Now()) {
		t.Errorf("%s = %q, want a value signed for session-abc and access id %q", podauth.Header, lastPodAuth, lastID)
	}
}

func TestHandleVerifyRefusesAVesselTheUserMayNotOpen(t *testing.T) {
	secret := []byte("0123456789abcdef0123456789abcdef")
	clk := &fakeClock{t: time.Now()}
	h := &Handler{config: Config{CookieSecret: secret, DashboardURL: "https://poseidon.example",
		SessionBaseDomain: "poseidon.example", Session: DefaultSessionConfig}, now: clk.now}
	revoked := false
	h.SetVesselGate(func(_ context.Context, _, vessel, exposure string) (bool, error) {
		return !revoked || vessel != "session-theirs" || exposure == "api", nil
	})
	store := newMemSessions()
	store.now = clk.now
	h.SetSessionStore(store)
	rec := signIn(t, h, &User{ID: "u-1", Sub: "1", Email: "riley@example.com"}, "rt")
	cookies := map[string]*http.Cookie{}
	for _, host := range []string{"session-mine.poseidon.example", "session-theirs.poseidon.example",
		"code.session-theirs.poseidon.example", "api.session-theirs.poseidon.example"} {
		cookies[host] = hostCookieFrom(t, h, rec, host)
	}
	spent := ticketFor(t, h, rec, "session-mine.poseidon.example")
	spend(h, "session-mine.poseidon.example", spent.query, spent.bind)
	stale := ticketFor(t, h, rec, "session-mine.poseidon.example")
	revoked = true
	const startOver = "https://poseidon.example/auth/login?rd=https%3A%2F%2Fsession-mine.poseidon.example%2Fx%3Fy%3D1"
	for _, tc := range []struct {
		name, target, host string
		cookieOf           string // the host whose cookie the request carries; "" for none
		ticket             handoff
		otherBrowser       bool
		advance            time.Duration
		want               int
		location           string
	}{
		{name: "own vessel", target: "/auth/verify/ws", host: "session-mine.poseidon.example", cookieOf: "session-mine.poseidon.example", want: http.StatusOK},
		{name: "their vessel", target: "/auth/verify/ws", host: "session-theirs.poseidon.example", cookieOf: "session-theirs.poseidon.example", want: http.StatusForbidden},
		{name: "their editor", target: "/auth/verify/", host: "code.session-theirs.poseidon.example", cookieOf: "code.session-theirs.poseidon.example", want: http.StatusForbidden},
		{name: "their exposure the gate opens", target: "/auth/verify/v1/health", host: "api.session-theirs.poseidon.example", cookieOf: "api.session-theirs.poseidon.example", want: http.StatusOK},
		{name: "missing host fails closed", target: "/auth/verify/ws", host: "", cookieOf: "session-mine.poseidon.example", want: http.StatusFound,
			location: "https://poseidon.example/auth/login?rd=https%3A%2F%2F%2Fws"},
		{
			name: "signed out goes to login", target: "/auth/verify/a/b?x=1", host: "session-mine.poseidon.example",
			want: http.StatusFound, location: "https://poseidon.example/auth/login?rd=https%3A%2F%2Fsession-mine.poseidon.example%2Fa%2Fb%3Fx%3D1",
		},
		{name: "another host's cookie", target: "/auth/verify/ws", host: "code.session-mine.poseidon.example", cookieOf: "session-mine.poseidon.example",
			want: http.StatusFound, location: "https://poseidon.example/auth/login?rd=https%3A%2F%2Fcode.session-mine.poseidon.example%2Fws"},
		{name: "spent ticket starts over", host: "session-mine.poseidon.example", ticket: spent, want: http.StatusFound, location: startOver},
		{name: "ticket on another host", host: "code.session-mine.poseidon.example", ticket: stale, want: http.StatusFound,
			location: "https://poseidon.example/auth/login?rd=https%3A%2F%2Fcode.session-mine.poseidon.example%2F"},
		{name: "ticket in another browser", host: "session-mine.poseidon.example", ticket: stale, otherBrowser: true, want: http.StatusFound, location: startOver},
		{name: "expired ticket", host: "session-mine.poseidon.example", ticket: stale, advance: ticketTTL + 2*time.Second, want: http.StatusFound, location: startOver},
	} {
		t.Run(tc.name, func(t *testing.T) {
			clk.advance(tc.advance)
			defer clk.advance(-tc.advance)
			var w *httptest.ResponseRecorder
			if tc.ticket.query != "" {
				bind := tc.ticket.bind
				if tc.otherBrowser {
					bind = nil
				}
				w = spend(h, tc.host, tc.ticket.query, bind)
			} else {
				req := httptest.NewRequest(http.MethodGet, tc.target, nil)
				req.Host = tc.host
				if c := cookies[tc.cookieOf]; c != nil {
					req.AddCookie(c)
				} else if tc.cookieOf != "" {
					t.Fatalf("no host cookie for %s", tc.cookieOf)
				}
				w = httptest.NewRecorder()
				h.HandleVerify(w, req)
			}
			loc := w.Header().Get("Location")
			if u, err := url.Parse(loc); err == nil && u.Query().Has("b") {
				q := u.Query()
				q.Del("b")
				u.RawQuery = q.Encode()
				loc = u.String()
			}
			if w.Code != tc.want || loc != tc.location {
				t.Errorf("verify = %d %q, want %d %q", w.Code, loc, tc.want, tc.location)
			}
			for _, c := range w.Result().Cookies() {
				if c.Name == "__Host-"+hostCookieBase {
					t.Errorf("a refused request set the host cookie")
				}
			}
		})
	}
	if c := hostCookieFrom(t, h, rec, "session-theirs.poseidon.example"); c != nil {
		t.Error("a ticket was minted for a vessel the gate refuses")
	}
	held := stale.bind
	poll := httptest.NewRequest(http.MethodGet, "/auth/verify/poll", nil)
	poll.Host = "session-mine.poseidon.example"
	poll.AddCookie(held)
	w := httptest.NewRecorder()
	h.HandleVerify(w, poll)
	if got := w.Result().Cookies(); len(got) != 1 || got[0].Name != held.Name {
		t.Errorf("a request holding a binding got %v, want the same binding renewed", got)
	}
	t.Run("podKey lookup error fails closed with 500", func(t *testing.T) {
		h.SetPodKey(func(context.Context, string) ([]byte, error) { return nil, errors.New("k8s down") })
		req := httptest.NewRequest(http.MethodGet, "/auth/verify/ws", nil)
		req.Host = "session-mine.poseidon.example"
		req.AddCookie(cookies["session-mine.poseidon.example"])
		w := httptest.NewRecorder()
		h.HandleVerify(w, req)
		if w.Code != http.StatusInternalServerError {
			t.Errorf("verify on podKey err = %d, want 500", w.Code)
		}
	})
}

func TestHandleVerifyStripsSessionCookiesAndSignsWakeAuth(t *testing.T) {
	secret := []byte("0123456789abcdef0123456789abcdef")
	now := time.Date(2026, 5, 1, 12, 0, 0, 0, time.UTC)
	h := &Handler{
		config: Config{CookieSecret: secret, DashboardURL: "https://poseidon.example", SessionBaseDomain: "poseidon.example"},
		now:    func() time.Time { return now },
	}
	h.SetSessionStore(newMemSessions())
	h.SetVesselGate(func(_ context.Context, _, vessel, _ string) (bool, error) {
		return vessel == "session-mine", nil
	})
	rec := signIn(t, h, &User{ID: "u-1", Sub: "1", Email: "riley@example.com"}, "rt")
	sessionCookie := hostCookieFrom(t, h, rec, "session-mine.poseidon.example")

	t.Run("strips session and state cookies while preserving non-standard dev cookies", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/auth/verify/ws", nil)
		req.Host = "session-mine.poseidon.example"
		req.Header.Add("Cookie", sessionCookie.Name+"="+sessionCookie.Value+"; "+sessionCookieName+"=x; "+stateCookiePrefix+"abc=xyz; dev_json={\"a\":1}")
		w := httptest.NewRecorder()
		h.HandleVerify(w, req)
		if w.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200", w.Code)
		}
		if got := w.Header().Get("Cookie"); got != `dev_json={"a":1}` {
			t.Errorf("Cookie = %q, want non-Poseidon cookie preserved verbatim", got)
		}
		if got := w.Header().Get(headerEnvoyRemove); got != "" {
			t.Errorf("%s = %q, want empty when dev cookies remain", headerEnvoyRemove, got)
		}
		wakeTok := w.Header().Get(HeaderWakeAuth)
		if wakeTok == "" {
			t.Fatalf("%s unset on 200", HeaderWakeAuth)
		}

		// Pass 2: Envoy internal redirect to /__poseidon/wake without the stripped cookie.
		// Must not mint pod-auth or extend the wake token TTL.
		h.SetPodKey(func(context.Context, string) ([]byte, error) { return []byte("vessel-token"), nil })
		now = now.Add(9 * time.Minute)
		wakeReq := httptest.NewRequest(http.MethodGet, "/auth/verify/__poseidon/wake", nil)
		wakeReq.Host = "session-mine.poseidon.example"
		wakeReq.Header.Set(HeaderWakeAuth, wakeTok)
		w2 := httptest.NewRecorder()
		h.HandleVerify(w2, wakeReq)
		if w2.Code != http.StatusOK {
			t.Fatalf("envoy wake pass 2 = %d, want 200", w2.Code)
		}
		if got := w2.Header().Get(podauth.Header); got != "" {
			t.Errorf("envoy wake pass 2 minted %s = %q, want empty", podauth.Header, got)
		}
		if got := w2.Header().Get(HeaderWakeAuth); got != wakeTok {
			t.Errorf("envoy wake pass 2 renewed wake token (%q != %q)", got, wakeTok)
		}
		if u, ok := h.WakeAuthenticatedUser(wakeReq); !ok || u.Email != "riley@example.com" {
			t.Errorf("WakeAuthenticatedUser = %+v, %v; want riley@example.com", u, ok)
		}

		// WakeAuthenticatedUser must bind strictly to r.Host and ignore X-Forwarded-Host.
		spoofReq := httptest.NewRequest(http.MethodGet, "/__poseidon/wake", nil)
		spoofReq.Host = "session-other.poseidon.example"
		spoofReq.Header.Set("X-Forwarded-Host", "session-mine.poseidon.example")
		spoofReq.Header.Set(HeaderWakeAuth, wakeTok)
		if u, ok := h.WakeAuthenticatedUser(spoofReq); ok {
			t.Errorf("WakeAuthenticatedUser trusted X-Forwarded-Host: got %+v", u)
		}

		// Percent-encoded wake path must be rejected (Envoy Exact:/__poseidon/wake would route it to the pod).
		encReq := httptest.NewRequest(http.MethodGet, "/auth/verify/__poseidon/%77ake", nil)
		encReq.Host = "session-mine.poseidon.example"
		encReq.Header.Set(HeaderWakeAuth, wakeTok)
		wEnc := httptest.NewRecorder()
		h.HandleVerify(wEnc, encReq)
		if wEnc.Code != http.StatusFound {
			t.Errorf("percent-encoded wake path = %d, want 302", wEnc.Code)
		}

		// Wake token must NOT authenticate non-wake paths or a different vessel.
		wsReq := httptest.NewRequest(http.MethodGet, "/auth/verify/ws", nil)
		wsReq.Host = "session-mine.poseidon.example"
		wsReq.Header.Set(HeaderWakeAuth, wakeTok)
		w3 := httptest.NewRecorder()
		h.HandleVerify(w3, wsReq)
		if w3.Code != http.StatusFound {
			t.Errorf("wake token on /ws = %d, want 302 redirect to login", w3.Code)
		}

		otherReq := httptest.NewRequest(http.MethodGet, "/auth/verify/__poseidon/wake", nil)
		otherReq.Host = "session-other.poseidon.example"
		otherReq.Header.Set(HeaderWakeAuth, wakeTok)
		w4 := httptest.NewRecorder()
		h.HandleVerify(w4, otherReq)
		if w4.Code != http.StatusFound || !strings.Contains(w4.Header().Get("Location"), "rd=https%3A%2F%2Fsession-other.poseidon.example%2F") {
			t.Errorf("wake token on other vessel = %d loc=%q, want 302 to host root", w4.Code, w4.Header().Get("Location"))
		}

		// Wake token expires strictly at original TTL even after a minute-9 replay.
		now = now.Add(2 * time.Minute)
		expReq := httptest.NewRequest(http.MethodGet, "/auth/verify/__poseidon/wake", nil)
		expReq.Host = "session-mine.poseidon.example"
		expReq.Header.Set(HeaderWakeAuth, w2.Header().Get(HeaderWakeAuth))
		wExp := httptest.NewRecorder()
		h.HandleVerify(wExp, expReq)
		if wExp.Code != http.StatusFound {
			t.Errorf("expired wake token after replay = %d, want 302", wExp.Code)
		}
		now = now.Add(-11 * time.Minute)
	})

	t.Run("only session cookie sets Envoy removal header", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/auth/verify/ws", nil)
		req.Host = "session-mine.poseidon.example"
		req.AddCookie(sessionCookie)
		w := httptest.NewRecorder()
		h.HandleVerify(w, req)
		if w.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200", w.Code)
		}
		if got := w.Header().Get("Cookie"); got != "" {
			t.Errorf("Cookie = %q, want empty", got)
		}
		if got := w.Header().Get(headerEnvoyRemove); got != "cookie" {
			t.Errorf("%s = %q, want cookie", headerEnvoyRemove, got)
		}
	})
}

func TestScheduleActivityBoundsConcurrencyAndPrunes(t *testing.T) {
	now := time.Date(2026, 5, 1, 12, 0, 0, 0, time.UTC)
	gate := make(chan struct{})
	started := make(chan struct{}, 32)
	var running, peak atomic.Int32
	h := &Handler{now: func() time.Time { return now }}
	h.SetActivityNotifier(func(string) {
		cur := running.Add(1)
		for {
			p := peak.Load()
			if cur <= p || peak.CompareAndSwap(p, cur) {
				break
			}
		}
		started <- struct{}{}
		<-gate
		running.Add(-1)
	})
	for i := range 32 {
		h.scheduleActivity("ves-" + string(rune('a'+i)))
	}
	for range maxConcurrentActivity {
		<-started
	}
	close(gate)
	for len(h.activitySem) > 0 {
		time.Sleep(time.Millisecond)
	}
	if peak.Load() != maxConcurrentActivity {
		t.Fatalf("peak concurrency = %d, want %d", peak.Load(), maxConcurrentActivity)
	}
	now = now.Add(activityDebounce + time.Second)
	h.scheduleActivity("ves-fresh")
	<-started
	h.activityMu.Lock()
	n := len(h.lastTouch)
	h.activityMu.Unlock()
	if n != 1 {
		t.Fatalf("lastTouch len after prune = %d, want 1", n)
	}
}

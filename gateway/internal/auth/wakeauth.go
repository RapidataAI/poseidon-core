package auth

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/RapidataAI/poseidon-core/pkg/hostutil"
)

const (
	// HeaderWakeAuth carries a short-lived, vessel-bound HMAC token minted by /auth/verify so
	// Envoy's internal 502-504 redirect to /__poseidon/wake can still identify the viewer after
	// /auth/verify strips the session cookie.
	HeaderWakeAuth = "X-Poseidon-Wake-Auth"

	headerEnvoyRemove = "X-Envoy-Auth-Headers-To-Remove"
	wakeAuthPath      = "/__poseidon/wake"
	wakeAuthTTL       = 10 * time.Minute
)

// StripSessionCookies removes the names, any name starting with one of prefixes, and any
// flow-state pairs from raw Cookie header values without re-parsing non-standard app/dev cookies.
func StripSessionCookies(cookieHeaders []string, prefixes []string, names ...string) (kept string, stripped bool) {
	var out []string
	for _, hdr := range cookieHeaders {
		for part := range strings.SplitSeq(hdr, ";") {
			pair := strings.TrimSpace(part)
			if pair == "" {
				continue
			}
			name, _, _ := strings.Cut(pair, "=")
			name = strings.TrimSpace(name)
			if slices.Contains(names, name) || strings.HasPrefix(name, stateCookiePrefix) ||
				slices.ContainsFunc(prefixes, func(p string) bool { return strings.HasPrefix(name, p) }) {
				stripped = true
				continue
			}
			out = append(out, pair)
		}
	}
	return strings.Join(out, "; "), stripped
}

func (h *Handler) applyVerifyCookies(w http.ResponseWriter, r *http.Request, user *User, vessel string, viaWakeAuth bool) {
	cfg := h.sessionConfig()
	kept, stripped := StripSessionCookies(r.Header.Values("Cookie"), []string{h.cookieName(scriptProofPrefix, bindCookiePrefix)},
		h.cookieName(scriptProofPrefix, cfg.CookieName), h.cookieName(hostPrefix, hostCookieBase), cfg.CookieName)
	switch {
	case kept != "":
		w.Header().Set("Cookie", kept)
	case stripped:
		w.Header().Set("Cookie", "")
		w.Header().Set(headerEnvoyRemove, "cookie")
	}
	if vessel == "" {
		return
	}
	if viaWakeAuth {
		// Echo the existing wake token verbatim so wake-only auth cannot extend its TTL.
		if existing := r.Header.Get(HeaderWakeAuth); existing != "" {
			w.Header().Set(HeaderWakeAuth, existing)
		}
		return
	}
	if tok := h.signWakeAuth(user, vessel, h.nowTime()); tok != "" {
		w.Header().Set(HeaderWakeAuth, tok)
	}
}

func (h *Handler) signWakeAuth(user *User, vessel string, now time.Time) string {
	if len(h.config.CookieSecret) == 0 || user == nil || user.ID == "" || vessel == "" {
		return ""
	}
	payload := base64.RawURLEncoding.EncodeToString([]byte(
		user.ID + "\x00" + user.Email + "\x00" + vessel + "\x00" + strconv.FormatInt(now.Add(wakeAuthTTL).Unix(), 10),
	))
	mac := hmac.New(sha256.New, h.DerivedKey("wake auth"))
	mac.Write([]byte(payload))
	return payload + "." + base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

func (h *Handler) verifyWakeAuth(tok, wantVessel string, now time.Time) (*User, bool) {
	if tok == "" || wantVessel == "" || len(h.config.CookieSecret) == 0 {
		return nil, false
	}
	payload, sigB64, ok := strings.Cut(tok, ".")
	if !ok || payload == "" || sigB64 == "" {
		return nil, false
	}
	gotSig, err := base64.RawURLEncoding.DecodeString(sigB64)
	if err != nil {
		return nil, false
	}
	mac := hmac.New(sha256.New, h.DerivedKey("wake auth"))
	mac.Write([]byte(payload))
	if !hmac.Equal(gotSig, mac.Sum(nil)) {
		return nil, false
	}
	raw, err := base64.RawURLEncoding.DecodeString(payload)
	if err != nil {
		return nil, false
	}
	parts := strings.Split(string(raw), "\x00")
	if len(parts) != 4 || parts[0] == "" || parts[2] != wantVessel {
		return nil, false
	}
	exp, err := strconv.ParseInt(parts[3], 10, 64)
	if err != nil || now.Unix() > exp {
		return nil, false
	}
	return &User{ID: parts[0], Email: parts[1]}, true
}

// WakeAuthenticatedUser identifies the viewer on /__poseidon/wake from either the host cookie
// or the vessel-bound HeaderWakeAuth token minted by /auth/verify before stripping the cookie.
func (h *Handler) WakeAuthenticatedUser(r *http.Request) (*User, bool) {
	if u, ok := h.hostUser(r, r.Host); ok {
		return u, true
	}
	host, _, _ := strings.Cut(r.Host, ":")
	vessel := hostutil.VesselNameFromHost(host, h.sessionBase())
	return h.verifyWakeAuth(r.Header.Get(HeaderWakeAuth), vessel, h.nowTime())
}

func (h *Handler) nowTime() time.Time {
	if h.now != nil {
		return h.now()
	}
	return time.Now()
}

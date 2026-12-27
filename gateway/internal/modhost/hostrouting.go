package modhost

import (
	"context"
	"net/http"
	"net/url"
	"reflect"
	"strings"

	"github.com/RapidataAI/poseidon-core/gateway/internal/agentapi"
	"github.com/RapidataAI/poseidon-core/gateway/internal/auth"
	"github.com/RapidataAI/poseidon-core/gateway/internal/hostroute"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
)

func (mh *moduleHost) Hosts() moduleapi.HostRoutes { return moduleHosts{mh} }

type moduleHosts struct{ mh *moduleHost }

func (m moduleHosts) routes() *hostroute.Routes {
	h := m.mh.h
	if h.svc.Hosts == nil {
		h.svc.Hosts = &hostroute.Routes{}
	}
	return h.svc.Hosts
}

func (m moduleHosts) Host(host string, h http.Handler) {
	if isNilHandler(h) {
		panic("modhost: module " + m.mh.m.man.ID + " registered host " + host + " without a handler")
	}
	m.register(func(r *hostroute.Routes, id string) error { return r.Host(id, host, h) })
}

func (m moduleHosts) Path(host, path string, h http.Handler) {
	if isNilHandler(h) {
		panic("modhost: module " + m.mh.m.man.ID + " registered host path " + host + path + " without a handler")
	}
	m.register(func(r *hostroute.Routes, id string) error { return r.Path(id, host, path, h) })
}

func (m moduleHosts) register(add func(*hostroute.Routes, string) error) {
	mod := m.mh.m
	if mod.sealed {
		panic("modhost: module " + mod.man.ID + " registered a host route outside Provision")
	}
	if err := add(m.routes(), mod.man.ID); err != nil {
		panic("modhost: module " + mod.man.ID + ": " + err.Error())
	}
}

func isNilHandler(h http.Handler) bool {
	if h == nil {
		return true
	}
	v := reflect.ValueOf(h)
	switch v.Kind() {
	case reflect.Func, reflect.Pointer, reflect.Interface, reflect.Map, reflect.Slice:
		return v.IsNil()
	}
	return false
}

// stubHosts answers a disabled or failed module's own hosts (Manifest.HostEnv) as its prefixes
// answer, rather than leaving them to the gateway's mux; /auth/ stays the gateway's.
func (h *Host) stubHosts(m *module) {
	for _, env := range m.man.HostEnv {
		host := urlHost(m.snapshot().Getenv(env))
		if host == "" || h.svc.Hosts == nil {
			continue
		}
		if err := h.svc.Hosts.Host(m.man.ID, host, stubHandler(m)); err != nil {
			h.cfg.Log.Error("modules: leaving a module's host to the gateway", "module", m.man.ID, "host", host, "error", err)
		}
	}
}

// urlHost is the host name of a URL, scheme optional; "" when there is none.
func urlHost(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	if !strings.Contains(raw, "://") {
		raw = "https://" + raw
	}
	u, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	return u.Hostname()
}

// Public is SurfacePublic: surfacePlan puts no core auth in front of its routes.
func (mh *moduleHost) Public() moduleapi.Router { return surfaceRouter{mh, moduleapi.SurfacePublic} }

func (mh *moduleHost) Identity() moduleapi.Identity {
	if id := mh.h.svc.Identity; id != nil {
		return scopedIdentity{id: mh.m.man.ID, inner: id}
	}
	return closedIdentity{}
}

// closedIdentity fails closed when no Identity service is configured.
type closedIdentity struct{}

func (closedIdentity) SignInRequired() bool { return true }
func (closedIdentity) SessionUser(*http.Request) (moduleapi.Viewer, bool) {
	return moduleapi.Viewer{}, false
}
func (closedIdentity) BearerVessel(*http.Request) (moduleapi.Viewer, bool) {
	return moduleapi.Viewer{}, false
}
func (closedIdentity) SigningKey(string) []byte { return nil }

var reservedSigningPurposes = map[string]bool{
	"wake auth":             true,
	"session refresh token": true,
	"host ticket":           true,
	"host cookie":           true,
}

// scopedIdentity isolates each module's SigningKey derivation from core and sibling modules.
type scopedIdentity struct {
	id    string
	inner moduleapi.Identity
}

func (s scopedIdentity) SignInRequired() bool { return s.inner.SignInRequired() }
func (s scopedIdentity) SessionUser(r *http.Request) (moduleapi.Viewer, bool) {
	return s.inner.SessionUser(r)
}
func (s scopedIdentity) BearerVessel(r *http.Request) (moduleapi.Viewer, bool) {
	return s.inner.BearerVessel(r)
}
func (s scopedIdentity) SigningKey(purpose string) []byte {
	p := strings.TrimSpace(purpose)
	if p == "" || reservedSigningPurposes[strings.ToLower(p)] ||
		strings.HasPrefix(strings.ToLower(p), "core:") ||
		strings.HasPrefix(strings.ToLower(p), "poseidon:") {
		return nil
	}
	if strings.HasPrefix(p, s.id+" ") {
		return s.inner.SigningKey(p)
	}
	return s.inner.SigningKey("module:" + s.id + ":" + p)
}

// Identity is core's moduleapi.Identity: the session cookie auth checks and the agent token
// agentapi checks. A nil Sessions is a gateway without sign-in; a nil Agents knows no vessel.
type Identity struct {
	Sessions *auth.Handler
	Agents   *agentapi.Authenticator
	// Paused rejects non-admin session users during maintenance when set.
	Paused func(ctx context.Context, userID string) error
	// HasAccess rejects session users without a platform role when set.
	HasAccess func(ctx context.Context, userID string) bool
}

var _ moduleapi.Identity = Identity{}

// SignInRequired implements moduleapi.Identity.
func (i Identity) SignInRequired() bool { return i.Sessions != nil }

// SessionUser implements moduleapi.Identity.
func (i Identity) SessionUser(r *http.Request) (moduleapi.Viewer, bool) {
	if i.Sessions == nil {
		return moduleapi.Viewer{}, false
	}
	u, ok := i.Sessions.AuthenticatedUser(r)
	if !ok || u == nil {
		return moduleapi.Viewer{}, false
	}
	if i.HasAccess != nil && !i.HasAccess(r.Context(), u.ID) {
		return moduleapi.Viewer{}, false
	}
	if i.Paused != nil && i.Paused(r.Context(), u.ID) != nil {
		return moduleapi.Viewer{}, false
	}
	return moduleapi.Viewer{UserID: u.ID, Email: u.Email, Name: u.Name, Surface: moduleapi.SurfaceDashboard}, true
}

// BearerVessel implements moduleapi.Identity for read-only non-agent surfaces (e.g. dump serving);
// SharedPolicy stays nil so any policy-checked handler fails closed if called via this path.
func (i Identity) BearerVessel(r *http.Request) (moduleapi.Viewer, bool) {
	if i.Agents == nil {
		return moduleapi.Viewer{}, false
	}
	v, err := i.Agents.Authenticate(r)
	if err != nil || v == nil {
		return moduleapi.Viewer{}, false
	}
	web := v.Spec.Profile != "" && i.Agents.EffectiveWeb(v)
	return moduleapi.Viewer{Surface: moduleapi.SurfaceAgent, Vessel: v.Name,
		VesselOwnerID: v.Spec.OwnerID, VesselOwnerEmail: v.Spec.OwnerEmail, VesselOwnerName: v.Spec.OwnerName,
		Profile: v.Spec.Profile, Web: web}, true
}

// SigningKey implements moduleapi.Identity.
func (i Identity) SigningKey(purpose string) []byte {
	if i.Sessions == nil {
		return nil
	}
	return i.Sessions.DerivedKey(purpose)
}

package moduleapi

import "net/http"

// HostRoutes serve a module's own host (a subdomain such as dump.<base>) before the gateway's routes;
// register in Provision. The gateway's own host, in-cluster names, addresses and a taken host refuse.
type HostRoutes interface {
	// Host serves every request for host (any case, any port) with h, except paths under
	// /auth/, which stay the gateway's so a person can sign in on that host first.
	Host(host string, h http.Handler)
	// Path serves requests for exactly host and path with h; it is checked before Host.
	Path(host, path string, h http.Handler)
}

// Identity tells a module who sent a request it serves outside the surfaces' auth (on its own
// host, or a path it gates itself), from the same credentials those surfaces check.
type Identity interface {
	// SignInRequired is false only where the gateway signs nobody in (local development
	// without OIDC); a module that gates on SessionUser then serves openly, as core does.
	SignInRequired() bool
	// SessionUser is the person the request's dashboard session cookie signs in.
	SessionUser(r *http.Request) (Viewer, bool)
	// BearerVessel is the vessel whose agent token the request bears (Authorization plus
	// X-Poseidon-Vessel), with its owner.
	BearerVessel(r *http.Request) (Viewer, bool)
	// SigningKey is a 32-byte key for a capability the module mints itself, alike on every
	// replica and distinct per purpose; nil where SignInRequired is false.
	SigningKey(purpose string) []byte
}

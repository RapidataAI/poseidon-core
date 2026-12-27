// Package hostroute serves requests by host before the gateway's mux: a feature's own
// subdomain, or one path on a host the gateway does not otherwise answer.
package hostroute

import (
	"errors"
	"fmt"
	"maps"
	"net"
	"net/http"
	"path"
	"slices"
	"strings"
	"sync"
)

// Routes are what modules registered; Wrap serves them in front of the mux.
type Routes struct {
	// Own are the gateway's own hosts, never handed out.
	Own []string

	mu     sync.RWMutex
	sealed bool
	hosts  map[string]route
	paths  map[string]route // host + path
}

type route struct {
	owner string
	h     http.Handler
}

// ErrSealed is a registration after the routes went live.
var ErrSealed = errors.New("hostroute: registered after the gateway started serving")

// Host serves every request for host with h, except paths under /auth/.
func (r *Routes) Host(owner, host string, h http.Handler) error {
	return r.add(owner, host, "", h)
}

var reservedCoreAuthPaths = []string{"/auth/login", "/auth/callback", "/auth/logout", "/auth/verify", "/__poseidon/auth"}

// ReservedAuthPaths returns a fresh copy of core auth paths modules may never claim on any host.
func ReservedAuthPaths() []string { return slices.Clone(reservedCoreAuthPaths) }

// ReservedGatewayPaths returns the core auth, API and asset paths no module may claim on the gateway mux.
func ReservedGatewayPaths() []string {
	return append(ReservedAuthPaths(), "/auth/verify/", "/api/auth/user", "/assets/")
}

// Path serves requests for exactly host and path with h, before any Host route.
func (r *Routes) Path(owner, host, p string, h http.Handler) error {
	if !strings.HasPrefix(p, "/") {
		return fmt.Errorf("hostroute: path %q must start with /", p)
	}
	clean := path.Clean(p)
	if clean != p && clean+"/" != p {
		return fmt.Errorf("hostroute: path %q must be canonical", p)
	}
	for _, reserved := range reservedCoreAuthPaths {
		if clean == reserved || strings.HasPrefix(clean, reserved+"/") {
			return fmt.Errorf("hostroute: path %q is a core auth path", p)
		}
	}
	return r.add(owner, host, p, h)
}

func (r *Routes) add(owner, host, routePath string, h http.Handler) error {
	host = strings.ToLower(strings.TrimSpace(host))
	if err := r.check(host); err != nil {
		return err
	}
	if h == nil {
		return fmt.Errorf("hostroute: %s registered %s%s without a handler", owner, host, routePath)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.sealed {
		return ErrSealed
	}
	table, key := &r.hosts, host
	if routePath != "" {
		table, key = &r.paths, host+routePath
	}
	if prev, taken := (*table)[key]; taken {
		return fmt.Errorf("hostroute: %s%s is %s's, not %s's", host, routePath, prev.owner, owner)
	}
	if *table == nil {
		*table = map[string]route{}
	}
	(*table)[key] = route{owner: owner, h: h}
	return nil
}

// check refuses a host whose traffic is the gateway's own: its public host, the in-cluster
// service names vessels call it by, loopback and bare addresses.
func (r *Routes) check(host string) error {
	switch {
	case host == "" || strings.ContainsAny(host, "/:@ ") || !strings.Contains(host, "."):
		return fmt.Errorf("hostroute: %q is not a fully qualified host name", host)
	case net.ParseIP(strings.Trim(host, "[]")) != nil:
		return fmt.Errorf("hostroute: %q is an address, not a host name", host)
	case strings.HasSuffix(host, ".local") || strings.Contains(host+".", ".svc."):
		return fmt.Errorf("hostroute: %q is an in-cluster name the gateway answers itself", host)
	case slices.ContainsFunc(r.Own, func(o string) bool { return strings.EqualFold(o, host) }):
		return fmt.Errorf("hostroute: %q is the gateway's own host", host)
	}
	return nil
}

// ServesHost reports whether a module serves the whole of host.
func (r *Routes) ServesHost(host string) bool {
	if r == nil {
		return false
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	_, ok := r.hosts[strings.ToLower(host)]
	return ok
}

// Withdraw drops owner's routes: a module that failed after registering them.
func (r *Routes) Withdraw(owner string) {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, table := range []map[string]route{r.hosts, r.paths} {
		for k, rt := range table {
			if rt.owner == owner {
				delete(table, k)
			}
		}
	}
}

// Wrap seals the routes and serves them in front of next.
func (r *Routes) Wrap(next http.Handler) http.Handler {
	r.mu.Lock()
	r.sealed = true
	hosts, paths := maps.Clone(r.hosts), maps.Clone(r.paths)
	r.mu.Unlock()
	if len(hosts) == 0 && len(paths) == 0 {
		return next
	}
	return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		host := requestHost(req)
		if rt, ok := paths[host+req.URL.Path]; ok {
			rt.h.ServeHTTP(w, req)
			return
		}
		if rt, ok := hosts[host]; ok && !strings.HasPrefix(req.URL.Path, "/auth/") {
			rt.h.ServeHTTP(w, req)
			return
		}
		next.ServeHTTP(w, req)
	})
}

func requestHost(r *http.Request) string {
	h := r.Host
	if hh, _, err := net.SplitHostPort(h); err == nil {
		h = hh
	}
	return strings.ToLower(h)
}

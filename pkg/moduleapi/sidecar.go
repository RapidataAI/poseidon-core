package moduleapi

import (
	"errors"
	"fmt"
	"net/http"
	"strings"
)

// SurfaceSidecar is a module's own process in a vessel pod beside the agent (the write-run runner),
// calling with a credential only it holds; its prefixes sit at the root ("/runner").
const SurfaceSidecar Surface = "sidecar"

// SidecarAuth authenticates a sidecar request and names its caller; an error answers 401 with its
// text. It is the route's only check: the host puts no core auth in front, and takes no route without one.
type SidecarAuth func(r *http.Request) (SidecarCaller, error)

// ErrSidecarAuthUnavailable wrapped in a SidecarAuth error answers 503: the credential could not be
// checked, so the caller should retry rather than give up.
var ErrSidecarAuthUnavailable = errors.New("the sidecar credential cannot be checked right now")

// SidecarCaller is whom a sidecar credential authenticates: a process in a vessel's own pod names
// that Vessel, a pod of its own names its RunPod.
type SidecarCaller struct {
	Vessel string
	RunPod string
}

// SidecarHandler serves h behind auth alone, with the Viewer {Surface: SurfaceSidecar, Vessel, RunPod:
// <the caller auth named>}. The host and moduletest serve sidecar routes through it.
func SidecarHandler(auth SidecarAuth, h http.Handler) http.Handler {
	if auth == nil || h == nil {
		panic("moduleapi: a sidecar route needs an authenticator and a handler")
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := auth(r)
		if err == nil && strings.TrimSpace(c.Vessel) == "" && strings.TrimSpace(c.RunPod) == "" {
			err = fmt.Errorf("unauthenticated")
		}
		if errors.Is(err, ErrSidecarAuthUnavailable) {
			http.Error(w, err.Error(), http.StatusServiceUnavailable)
			return
		}
		if err != nil {
			http.Error(w, err.Error(), http.StatusUnauthorized)
			return
		}
		v := Viewer{Surface: SurfaceSidecar, Vessel: c.Vessel, RunPod: c.RunPod}
		h.ServeHTTP(w, r.WithContext(WithViewer(r.Context(), v)))
	})
}

// checkRootPrefix keeps a root surface's prefix (sidecar, public) out of every other surface's
// root, where it would read as a route behind that surface's auth.
func checkRootPrefix(s Surface, p string) error {
	for _, o := range surfaces {
		if root := o.Root(); root != "/" && strings.HasPrefix(p+"/", root) {
			return fmt.Errorf("%s path %q sits under the %s surface's %s", s, p, o, root)
		}
	}
	return nil
}

package modhost

import (
	"net/http"

	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
)

// Sidecar is the only way onto SurfaceSidecar: each route is served through
// moduleapi.SidecarHandler with the module's own auth, and surfacePlan adds no core auth.
func (mh *moduleHost) Sidecar(auth moduleapi.SidecarAuth) moduleapi.Router {
	if auth == nil {
		panic("modhost: module " + mh.m.man.ID + " registered sidecar routes without an authenticator")
	}
	return sidecarRouter{mh: mh, auth: auth}
}

type sidecarRouter struct {
	mh   *moduleHost
	auth moduleapi.SidecarAuth
}

func (r sidecarRouter) Handle(pattern string, h http.Handler) {
	if isNilHandler(h) {
		panic("modhost: module " + r.mh.m.man.ID + " registered sidecar " + pattern + " without a handler")
	}
	r.mh.add(moduleapi.SurfaceSidecar, pattern, moduleapi.SidecarHandler(r.auth, h), moduleapi.Note{})
}

func (r sidecarRouter) HandleFunc(pattern string, h func(http.ResponseWriter, *http.Request)) {
	if h == nil {
		panic("modhost: module " + r.mh.m.man.ID + " registered sidecar " + pattern + " without a handler")
	}
	r.Handle(pattern, http.HandlerFunc(h))
}

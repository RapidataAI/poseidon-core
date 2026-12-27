package moduleapi

import (
	"context"

	"github.com/RapidataAI/poseidon-core/pkg/sharedpolicy"
)

// Viewer is who is calling a module route, as the surface's auth established it.
type Viewer struct {
	// UserID is the signed-in person on the dashboard and page surfaces, the key of their
	// per-person rows; Email and Name show them. All empty on the agent and webhook surfaces.
	UserID string
	Email  string
	Name   string

	Surface Surface

	// Vessel names the calling vessel on the agent surface. The owner fields are the
	// person it works for: credit what the vessel creates to them.
	Vessel           string
	VesselOwnerID    string
	VesselOwnerEmail string
	VesselOwnerName  string
	// RunPod is the pod of its own a sidecar credential is bound to (the write-run runner's run pod).
	RunPod string
	// Profile is the calling vessel's Profile, "" for a full vessel; Web is that profile's Web.
	Profile string
	Web     bool
	// SharedPolicy is the resolved shared-vessel policy for SurfaceAgent requests; nil fails closed.
	SharedPolicy *sharedpolicy.Policy
}

type viewerKey struct{}

// WithViewer returns ctx carrying v; the gateway's surface routers call it, and tests do.
func WithViewer(ctx context.Context, v Viewer) context.Context {
	return context.WithValue(ctx, viewerKey{}, v)
}

// ViewerFromContext returns the request's Viewer; ok is false when nobody is
// authenticated (a webhook, or the dashboard with sign-in switched off).
func ViewerFromContext(ctx context.Context) (Viewer, bool) {
	v, ok := ctx.Value(viewerKey{}).(Viewer)
	return v, ok
}

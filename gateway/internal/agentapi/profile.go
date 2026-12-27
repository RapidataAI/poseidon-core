package agentapi

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"

	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
)

// lifecycle are the routes any vessel needs to run its own session and chat; a profiled vessel
// reaches these and its profile's Routes, nothing else on /agent.
var lifecycle = moduleapi.Profile{Routes: []string{
	"GET /agent/snapshot", "GET /agent/packs",
	"/agent/chat/stream", "/agent/chat/title",
	"/agent/chat/command",
	"/agent/events", "/agent/keepalive", "/agent/question", "/agent/image",
	"/agent/transcripts",
}}

type profileContextKey struct{}

// ProfileFromContext is the profile of the vessel Middleware authenticated; zero for a full vessel.
func ProfileFromContext(ctx context.Context) moduleapi.Profile {
	p, _ := ctx.Value(profileContextKey{}).(moduleapi.Profile)
	return p
}

func (a *Authenticator) withProfile(ctx context.Context, v *poseidonv1alpha1.Vessel) context.Context {
	if v.Spec.Profile == "" {
		return ctx
	}
	var p moduleapi.Profile
	if a.Profile != nil {
		p, _ = a.Profile(v.Spec.Profile)
	}
	p.Name = v.Spec.Profile
	if a.EffectiveWeb(v) {
		p.Web = true
	}
	return context.WithValue(ctx, profileContextKey{}, p)
}

// EffectiveWeb reports whether v retains web access from either its pinned snapshot or the live manifest.
func (a *Authenticator) EffectiveWeb(v *poseidonv1alpha1.Vessel) bool {
	if v == nil || v.Spec.Profile == "" {
		return false
	}
	if v.Spec.Snapshot != nil && v.Spec.Snapshot.Profile != nil && v.Spec.Snapshot.Profile.Web {
		return true
	}
	if a != nil && a.Profile != nil {
		if p, ok := a.Profile(v.Spec.Profile); ok && p.Web {
			return true
		}
	}
	return false
}

// ErrProfileRefused is a profiled vessel calling a route its profile does not admit.
var ErrProfileRefused = errors.New("this vessel's profile does not allow that route")

// admits reports whether v may call r: any route for a full vessel, else its lifecycle and profile
// routes. A profile no running module declares keeps only the lifecycle routes.
func (a *Authenticator) admits(v *poseidonv1alpha1.Vessel, r *http.Request) bool {
	if v.Spec.Profile == "" || lifecycle.Allows(r.Method, r.URL.Path) || pinnedAllows(v, r) {
		return true
	}
	if a.Profile == nil {
		return false
	}
	p, ok := a.Profile(v.Spec.Profile)
	return ok && p.Allows(r.Method, r.URL.Path)
}

// pinnedAllows admits what the vessel's pinned profile grants: its secrets (read, filtered by the
// handler) and its MCP servers' proxy.
func pinnedAllows(v *poseidonv1alpha1.Vessel, r *http.Request) bool {
	if v.Spec.Snapshot == nil || v.Spec.Snapshot.Profile == nil {
		return false
	}
	if r.URL.Path == "/agent/secrets" {
		return r.Method == http.MethodGet
	}
	id, _, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/agent/mcp/"), "/")
	return strings.HasPrefix(r.URL.Path, "/agent/mcp/") && slices.Contains(v.Spec.Snapshot.Profile.MCP, id)
}

// ProfileSecrets is the env names a profiled vessel may read; ok is false for a full vessel.
func ProfileSecrets(v *poseidonv1alpha1.Vessel) (names []string, ok bool) {
	if v.Spec.Profile == "" {
		return nil, false
	}
	if v.Spec.Snapshot != nil && v.Spec.Snapshot.Profile != nil {
		return v.Spec.Snapshot.Profile.Secrets, true
	}
	return nil, true
}

package web

import (
	"context"
	"net/http"
	"strings"

	"github.com/RapidataAI/poseidon-core/gateway/internal/auth"
	"github.com/RapidataAI/poseidon-core/gateway/internal/authz"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
)

// policy is the role policy every handler check asks.
func (d *deps) policy() authz.Service {
	if d.authzPolicy != nil {
		return *d.authzPolicy
	}
	return authz.Service{}
}

// permits answers permission checks; handler tests set one as deps.modulePolicy.
type permits interface {
	Can(ctx context.Context, userID string, p moduleapi.Permission) bool
}

// opensModule reports whether userID holds module's "<id>.view", which its actions, overlays and badges need.
// Only the gateway's policy knows the modules' permissions, so without it no module opens.
func (d *deps) opensModule(ctx context.Context, userID, module string) bool {
	if d.modulePolicy != nil {
		return d.modulePolicy.Can(ctx, userID, moduleapi.ViewPermissionOf(module))
	}
	return d.policy().Can(ctx, userID, moduleapi.ViewPermissionOf(module))
}

// rbacAllowed asks the policy whether the signed-in caller may do c; nobody signed in is an admin only with auth disabled.
func (d *deps) rbacAllowed(ctx context.Context, c moduleapi.Capability) bool {
	userID := ""
	if u := auth.UserFromContext(ctx); u != nil {
		userID = u.ID
	}
	return d.policy().Can(ctx, userID, c)
}

// AccessGate refuses people with no platform role: nobody bound them, or a group of theirs, to one.
// /api/maintenance stays open so the SPA can still report maintenance.
func (h *Handler) AccessGate(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r = r.WithContext(authz.WithRoleMemo(r.Context()))
		if r.URL.Path == "/api/maintenance" {
			next.ServeHTTP(w, r)
			return
		}
		if !h.policy().HasAccess(r.Context(), callerID(r)) {
			const msg = "Your account does not have access to Poseidon. Ask an admin to grant you a role."
			if strings.HasPrefix(r.URL.Path, "/api/") {
				writeJSONError(w, http.StatusForbidden, "no_access", msg)
			} else {
				http.Error(w, msg, http.StatusForbidden)
			}
			return
		}
		next.ServeHTTP(w, r)
	})
}

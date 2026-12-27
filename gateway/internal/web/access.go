package web

import (
	"context"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/RapidataAI/poseidon-core/gateway/internal/auth"
	"github.com/RapidataAI/poseidon-core/gateway/internal/authz"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
)

// Access serves the read-only Access page: the permission catalog, roles, bindings and who holds what.
type Access struct {
	Catalog  *authz.Catalog
	Bindings *authz.PolicyHolder
	Policy   *authz.Service
	// Subjects lists every person as a permission check reads them.
	Subjects func(ctx context.Context) ([]authz.Subject, error)
}

// HandleCatalog serves GET /api/access/catalog.
func (a Access) HandleCatalog(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, a.Catalog.Entries())
}

// HandleRoles serves GET /api/access/roles.
func (a Access) HandleRoles(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, a.Bindings.Load().Roles())
}

// HandleBindings serves GET /api/access/bindings.
func (a Access) HandleBindings(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, a.Bindings.Load().Bindings())
}

// accessPerson is one person on the People tab.
type accessPerson struct {
	Email    string            `json:"email"`
	Roles    []authz.RoleGrant `json:"roles"`
	Groups   []string          `json:"groups"`
	GroupsAt *time.Time        `json:"groupsAt"`
}

// HandlePeople serves GET /api/access/people[?email=]: everyone needs core.manage-members, yourself does not. The list
// leaves out people who hold no role and have not signed in within GroupsMaxAge; ?email= still finds them.
func (a Access) HandlePeople(w http.ResponseWriter, r *http.Request) {
	user := auth.UserFromContext(r.Context())
	if user == nil || strings.TrimSpace(user.ID) == "" {
		writeJSONError(w, http.StatusUnauthorized, "unauthenticated", "sign in to see who holds which role")
		return
	}
	ctx := r.Context()
	email := moduleapi.NormalizeEmail(r.URL.Query().Get("email"))
	self := email != "" && email == moduleapi.NormalizeEmail(user.Email)
	if !self && !a.Policy.Can(ctx, user.ID, moduleapi.PermManageMembers) {
		writeJSONError(w, http.StatusForbidden, "forbidden", "only people who manage members see everyone's roles")
		return
	}
	subjects, err := a.Subjects(ctx)
	if err != nil {
		slog.ErrorContext(ctx, "access: listing people failed", "err", err)
		writeJSONError(w, http.StatusInternalServerError, "internal", "failed to list people")
		return
	}
	out := []accessPerson{}
	for _, s := range subjects {
		if email != "" && s.Email != email {
			continue
		}
		roles, err := a.Policy.Explain(s)
		if err != nil {
			writeJSONError(w, http.StatusServiceUnavailable, "not_ready", "roles and bindings are not loaded yet")
			return
		}
		if email == "" && len(roles) == 0 && !a.Policy.SyncedRecently(s) {
			continue
		}
		p := accessPerson{Email: s.Email, Roles: roles, Groups: s.Groups}
		if p.Groups == nil {
			p.Groups = []string{}
		}
		if !s.GroupsAt.IsZero() {
			at := s.GroupsAt
			p.GroupsAt = &at
		}
		out = append(out, p)
	}
	writeJSON(w, out)
}

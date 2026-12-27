// Package authz is the gateway's platform role policy: who may book compute (spawn a vessel,
// launch approved work, reassign it, approve a write run) and who is an admin. What code can land stays
// with GitHub and the assignee's own token. docs/design/authz.md has the model and its history.
package authz

import (
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
)

// The built-in roles, as a binding's roleRef names them.
const (
	RoleAdmin  = string(moduleapi.RoleAdmin)
	RoleMember = string(moduleapi.RoleMember)
	RoleViewer = string(moduleapi.RoleViewer)
)

// NoRole is HighestRole's answer for a person who holds no role; the dashboard shows them the no-access page.
const NoRole moduleapi.Role = "none"

// coreCapabilities is who holds each permission core declares (CorePermissions). A member lifts
// viewer when a person carries both, because AtLeast takes the highest role.
var coreCapabilities = func() map[moduleapi.Permission]moduleapi.Role {
	out := map[moduleapi.Permission]moduleapi.Role{}
	for _, r := range CorePermissions {
		out[r.Permission] = r.DefaultRole
	}
	return out
}()

package server

import (
	"slices"

	"github.com/RapidataAI/poseidon-core/gateway/internal/auth"
)

// adminsOf is listed (gateway.authz.admins) and, under local sign-in, its one person: the admins every compiled
// policy holds in memory.
func adminsOf(listed []string, local *auth.LocalConfig) []string {
	admins := slices.Clone(listed)
	if local != nil {
		admins = append(admins, local.Email)
	}
	return admins
}

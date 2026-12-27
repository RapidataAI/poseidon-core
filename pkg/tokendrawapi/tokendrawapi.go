// Package tokendrawapi is the contract of the module that picks which of a person's tokens a fresh vessel mounts.
// Any one module may offer it; without one, or with that module off, a vessel mounts its owner's default token.
package tokendrawapi

import (
	"context"

	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
)

// Drawer picks one of the owner's tokens by id; it never sees a token's value. ok false, an id outside tokenIDs or an
// answer after ctx ended mounts defaultID.
type Drawer interface {
	DrawToken(ctx context.Context, ownerID string, tokenIDs []string, defaultID string) (tokenID string, ok bool)
}

var service = moduleapi.ServiceKey[Drawer]{Name: moduleapi.TokenDrawService}

// Offer publishes d as the deployment's Drawer, from a module's Provision.
func Offer(services moduleapi.ServicePoint, d Drawer) { service.Offer(services, d) }

// Use is the Drawer offered now. Ask at each draw: it resolves only once every module's Mount is over, and its
// module may fail later.
func Use(services moduleapi.ServicePoint) (Drawer, bool) { return service.Use(services) }

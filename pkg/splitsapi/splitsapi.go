// Package splitsapi is what the splits module offers the modules that use it: where a vessel
// sits in the feature tree. A module lists "splits" in Manifest.Uses and checks Use's ok.
package splitsapi

import (
	"context"

	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
)

// ServiceName is what the splits module offers its Tree under.
const ServiceName = ModuleID + ".tree"

// ModuleID is the splits module's id, for Manifest.Requires and Uses.
const ModuleID = "splits"

// Tree reads the feature tree.
type Tree interface {
	// Parents returns the vessel each of vessels was spawned under; a root is absent.
	Parents(ctx context.Context, vessels []string) (map[string]string, error)
}

// Use is the splits module's Tree from services; ok is false while splits is off.
func Use(services moduleapi.ServicePoint) (Tree, bool) { return service.Use(services) }

// Offer publishes the splits module's Tree, from its Provision.
func Offer(services moduleapi.ServicePoint, t Tree) { service.Offer(services, t) }

var service = moduleapi.ServiceKey[Tree]{Name: ServiceName}

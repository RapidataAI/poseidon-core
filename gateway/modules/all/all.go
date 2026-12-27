// Package all lists the feature modules compiled into this gateway, one line each.
// A deployment switches one on in Helm values (modules.<id>.enabled: true), not here.
package all

import "github.com/RapidataAI/poseidon-core/pkg/moduleapi"

// Compiled returns every compiled-in module in registry order.
func Compiled() []moduleapi.Module { return Core() }

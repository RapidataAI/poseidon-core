// Package browser is browser automation as a module: Chromium, Playwright MCP and the verification-recording
// server ship in its vessel image (image/), mounted only in vessels spawned while it is on.
package browser

import (
	"context"

	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
)

type module struct{}

// New returns the browser module.
func New() moduleapi.Module { return module{} }

func (module) Manifest() moduleapi.Manifest {
	return moduleapi.Manifest{
		ID:     "browser",
		Title:  "Browser automation",
		Owners: []string{"@LucStr"},
		// The recording server gates each request by its path token, so reviewers without SSO can watch.
		Vessel: &moduleapi.VesselPart{Exposures: []moduleapi.Exposure{{Name: "recording", Port: 8930, Public: true}}},
	}
}

func (module) Provision(context.Context, moduleapi.Host) error { return nil }

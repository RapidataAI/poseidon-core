package vessel

import (
	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
)

// This file is the gateway's work-state engine. Work-state lives in Postgres
// (vessels.work_state), never on the CR, so all derivation runs here.

// seedWorkState is the initial work-state a freshly mirrored vessel gets. A
// mirrored vessel always has a started pod, and a started vessel is always
// `building` — even when it boots without a prompt and opens by scoping, there
// is no separate `planning`/intake stage (that's `draft`, which only ever
// applies to a card with no started vessel). Applied at product-item creation;
// every later transition flows through SetWorkState / the fold.
func seedWorkState(_ *poseidonv1alpha1.Vessel) moduleapi.WorkState {
	return moduleapi.WorkBuilding
}

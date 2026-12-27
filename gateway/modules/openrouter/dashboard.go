package openrouter

import (
	"log/slog"
	"net/http"
	"time"

	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
)

// openRouterModelsResponse is what the model picker renders. FetchedAt and
// Stale are part of the contract rather than debug fields: a picker showing a
// day-old catalog should say so, because the model a user cannot find may
// simply not be in the copy they are looking at.
type openRouterModelsResponse struct {
	Models    []Model   `json:"models"`
	FetchedAt time.Time `json:"fetchedAt"`
	Stale     bool      `json:"stale"`
	// Providers are the deployment's OpenAI-compatible endpoints, omitted when it has none.
	Providers []Endpoint `json:"providers,omitempty"`
}

type dashboard struct {
	catalog   *Catalog
	endpoints []Endpoint
	log       *slog.Logger
}

// HandleOpenRouterModels serves GET /api/models/openrouter — the cached,
// filtered OpenRouter catalog backing the OpenCode model picker.
//
// It answers 503 only when the gateway has never managed a successful fetch,
// which is the one state with nothing to render. Every later upstream failure
// serves the last good list with Stale set, because an empty picker reads as a
// broken deployment while a slightly old one is simply correct-yesterday.
func (d dashboard) HandleOpenRouterModels(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	res, err := d.catalog.Models(r.Context())
	if err != nil && len(d.endpoints) > 0 {
		// An endpoint still has models to pick while OpenRouter is unreachable, as on an air-gapped cluster.
		res, err = Result{Models: []Model{}, Stale: true}, nil
	}
	if err != nil {
		d.log.WarnContext(r.Context(), "openrouter catalog unavailable", "error", err)
		moduleapi.WriteError(w, http.StatusServiceUnavailable, "catalog_unavailable",
			"could not reach the OpenRouter model catalog; try again shortly")
		return
	}
	// A stale list is cacheable for less time than a fresh one: the browser
	// should come back promptly once the upstream recovers, but a fresh list
	// need not be re-fetched on every picker open.
	maxAge := "300"
	if res.Stale {
		maxAge = "30"
	}
	w.Header().Set("Cache-Control", "private, max-age="+maxAge)
	moduleapi.WriteJSON(w, openRouterModelsResponse{Models: res.Models, FetchedAt: res.FetchedAt, Stale: res.Stale,
		Providers: d.endpoints})
}

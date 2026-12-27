package openrouter

import (
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/RapidataAI/poseidon-core/pkg/openrouterapi"
)

// EndpointsEnv carries modules.openrouter.providers as the chart renders it, to the gateway and every vessel.
const EndpointsEnv = "POSEIDON_OPENCODE_PROVIDERS"

// Endpoint is a deployment's OpenAI-compatible provider: its models run in OpenCode as ID+"/"+model.
type Endpoint struct {
	ID     string          `json:"id"`
	Name   string          `json:"name"`
	Models []EndpointModel `json:"models"`
}

// EndpointModel is one model an Endpoint serves, as the picker lists it.
type EndpointModel struct {
	ID            string `json:"id"`
	Name          string `json:"name,omitempty"`
	ContextLength int    `json:"contextLength,omitempty"`
}

var endpointIDPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9-]*$`)

// parseEndpoints reads EndpointsEnv; "" is none. One endpoint for now, so its prefix can be the harness's own.
func parseEndpoints(raw string) ([]Endpoint, error) {
	if strings.TrimSpace(raw) == "" {
		return nil, nil
	}
	var eps []Endpoint
	if err := json.Unmarshal([]byte(raw), &eps); err != nil {
		return nil, fmt.Errorf("%s: %w", EndpointsEnv, err)
	}
	if len(eps) > 1 {
		return nil, fmt.Errorf("%s: %d providers, at most one is supported", EndpointsEnv, len(eps))
	}
	for _, ep := range eps {
		switch {
		case !endpointIDPattern.MatchString(ep.ID):
			return nil, fmt.Errorf("%s: provider id %q: want lower-case words joined by '-'", EndpointsEnv, ep.ID)
		case ep.ID+"/" == openrouterapi.ModelPrefix:
			return nil, fmt.Errorf("%s: provider id %q is OpenRouter's own", EndpointsEnv, ep.ID)
		case len(ep.Models) == 0:
			return nil, fmt.Errorf("%s: provider %s lists no models", EndpointsEnv, ep.ID)
		}
		for i, m := range ep.Models {
			repeated := slices.ContainsFunc(ep.Models[:i], func(o EndpointModel) bool { return o.ID == m.ID })
			if strings.TrimSpace(m.ID) == "" || repeated {
				return nil, fmt.Errorf("%s: provider %s: model %d has an empty or repeated id", EndpointsEnv, ep.ID, i)
			}
		}
	}
	return eps, nil
}

// endpointFor is the configured endpoint whose prefix model carries, and whether it lists the model.
func endpointFor(eps []Endpoint, model string) (ep Endpoint, listed, ok bool) {
	for _, ep := range eps {
		if rest, found := strings.CutPrefix(model, ep.ID+"/"); found {
			return ep, slices.ContainsFunc(ep.Models, func(m EndpointModel) bool { return m.ID == rest }), true
		}
	}
	return Endpoint{}, false, false
}

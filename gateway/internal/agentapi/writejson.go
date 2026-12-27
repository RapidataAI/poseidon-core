package agentapi

import (
	"net/http"

	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
)

// writeJSON is the agent routes' JSON reply, the same bytes a module writes with
// moduleapi.WriteJSONStatus.
func writeJSON(w http.ResponseWriter, status int, v any) { moduleapi.WriteJSONStatus(w, status, v) }

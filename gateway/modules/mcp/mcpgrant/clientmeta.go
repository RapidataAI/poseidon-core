package mcpgrant

import (
	"encoding/json"
	"net/http"
)

// ClientMetadataPath is where the public host serves the gateway's client metadata document.
const ClientMetadataPath = "/auth/mcp/client.json"

// ClientMetadata serves the document an authorization server fetches when the client_id is its URL
// (draft-ietf-oauth-client-id-metadata-document); client_id must equal that URL byte for byte.
func ClientMetadata(clientID, redirectURL string) http.Handler {
	body, _ := json.Marshal(map[string]any{
		"client_id":                  clientID,
		"client_name":                "Poseidon",
		"redirect_uris":              []string{redirectURL},
		"grant_types":                []string{"authorization_code", "refresh_token"},
		"response_types":             []string{"code"},
		"token_endpoint_auth_method": "none",
	})
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "public, max-age=3600")
		_, _ = w.Write(body)
	})
}

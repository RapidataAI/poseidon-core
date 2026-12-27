package mcpgrant

import (
	"encoding/json"
	"fmt"
	"net/url"
	"strconv"
	"strings"
)

// OrgClientSecretEnv is the env var holding the secret of entry i of POSEIDON_MCP_OAUTH_CLIENTS.
func OrgClientSecretEnv(i int) string { return "POSEIDON_MCP_OAUTH_CLIENT_SECRET_" + strconv.Itoa(i) }

// OrgClientsFromEnv parses POSEIDON_MCP_OAUTH_CLIENTS, [{tokenOrigin, clientID, teamID}], each secret in
// OrgClientSecretEnv(i). An entry without a clientID is skipped; one with a clientID but no secret is an error.
func OrgClientsFromEnv(raw string, getenv func(string) string) (map[string]OrgClient, error) {
	out := map[string]OrgClient{}
	if strings.TrimSpace(raw) == "" {
		return out, nil
	}
	var entries []struct {
		TokenOrigin string `json:"tokenOrigin"`
		ClientID    string `json:"clientID"`
		TeamID      string `json:"teamID"`
	}
	if err := json.Unmarshal([]byte(raw), &entries); err != nil {
		return nil, fmt.Errorf("POSEIDON_MCP_OAUTH_CLIENTS: %w", err)
	}
	for i, e := range entries {
		if strings.TrimSpace(e.ClientID) == "" {
			continue
		}
		o := strings.TrimSpace(e.TokenOrigin)
		u, err := url.Parse(o)
		if err != nil || u.Scheme != "https" || u.Host == "" || o != origin(o) {
			return nil, fmt.Errorf("POSEIDON_MCP_OAUTH_CLIENTS[%d]: tokenOrigin %q is not an https origin "+
				"like https://oauth2.googleapis.com", i, e.TokenOrigin)
		}
		if _, dup := out[o]; dup {
			return nil, fmt.Errorf("POSEIDON_MCP_OAUTH_CLIENTS[%d]: a second client for %s", i, o)
		}
		oc := OrgClient{ClientID: strings.TrimSpace(e.ClientID),
			ClientSecret: strings.TrimSpace(getenv(OrgClientSecretEnv(i))), TeamID: strings.TrimSpace(e.TeamID)}
		if oc.ClientSecret == "" {
			return nil, fmt.Errorf("POSEIDON_MCP_OAUTH_CLIENTS[%d]: %s has no secret in %s", i, o, OrgClientSecretEnv(i))
		}
		out[o] = oc
	}
	return out, nil
}

package mcpgrant

import (
	"bytes"
	"fmt"
	"net/http"
	"strings"
)

// InsufficientScope reports whether an upstream answer says the grant's token lacks an OAuth scope.
func InsufficientScope(status int, hdr http.Header, body []byte) bool {
	if status != http.StatusForbidden {
		return false
	}
	if strings.Contains(hdr.Get("WWW-Authenticate"), "insufficient_scope") {
		return true
	}
	return bytes.Contains(body, []byte("insufficient authentication scopes")) ||
		bytes.Contains(body, []byte(`"insufficientPermissions"`)) ||
		bytes.Contains(body, []byte("ACCESS_TOKEN_SCOPE_INSUFFICIENT"))
}

// ScopeError tells the agent what to ask the owner when InsufficientScope holds.
func ScopeError(title string) error {
	return fmt.Errorf("%s grant lacks a scope this server now needs; the owner reconnects it in Poseidon Settings", title)
}

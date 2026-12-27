package web

import (
	"net/http"
	"strings"

	"github.com/RapidataAI/poseidon-core/gateway/internal/auth"
)

// callerID returns the authenticated caller's users.id, or "" when unauthenticated.
func callerID(r *http.Request) string {
	if user := auth.UserFromContext(r.Context()); user != nil {
		return strings.TrimSpace(user.ID)
	}
	return ""
}

func requireUser(w http.ResponseWriter, r *http.Request) (*auth.User, bool) {
	user := auth.UserFromContext(r.Context())
	if user == nil || strings.TrimSpace(user.ID) == "" {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return nil, false
	}
	return user, true
}

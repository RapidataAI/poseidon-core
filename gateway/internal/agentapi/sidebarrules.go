package agentapi

import (
	"net/http"
)

// SidebarRulesHandler serves GET and PUT /agent/sidebar/rules: the personal sidebar rules of the
// vessel's owner, the same request and response as /api/sidebar/rules (PUT ?dry=1 previews).
type SidebarRulesHandler struct {
	Chats chatAuthorResolver
	Serve func(w http.ResponseWriter, r *http.Request, userID string)
}

// Handle acts for the vessel's owner only: a chat someone else opened on the vessel is refused.
func (h *SidebarRulesHandler) Handle(w http.ResponseWriter, r *http.Request) {
	v := VesselFromContext(r.Context())
	if v == nil {
		http.Error(w, "unauthenticated", http.StatusUnauthorized)
		return
	}
	if r.Method != http.MethodGet && r.Method != http.MethodPut {
		w.Header().Set("Allow", "GET, PUT")
		http.Error(w, http.StatusText(http.StatusMethodNotAllowed), http.StatusMethodNotAllowed)
		return
	}
	key, ok := callerSessionKey(r, r.URL.Query().Get("sessionKey"))
	if !ok {
		http.Error(w, "sessionKey and "+SessionHeader+" name different sessions", http.StatusBadRequest)
		return
	}
	who, status, why := sessionOwner(r.Context(), h.Chats, v, key)
	if status != 0 {
		http.Error(w, why, status)
		return
	}
	if who == "" {
		http.Error(w, "this vessel has no owner to act for", http.StatusForbidden)
		return
	}
	h.Serve(w, r, who)
}

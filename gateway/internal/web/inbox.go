package web

import (
	"net/http"
	"strings"

	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"

	"github.com/RapidataAI/poseidon-core/gateway/internal/inbox"
)

// HandleInbox serves GET /api/inbox?owner=<users.id> — a per-person, prioritised
// list of everything waiting on that person. Owner defaults to the authenticated
// user; someone else's needs core.open-any-chat.
func (h *Handler) HandleInbox(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	owner := strings.TrimSpace(r.URL.Query().Get("owner"))
	viewer := viewerFrom(r.Context())
	if owner == "" {
		owner = viewer.UserID
	}
	if owner == "" {
		http.Error(w, "owner required", http.StatusBadRequest)
		return
	}
	if owner != viewer.UserID {
		if !h.policy().Can(r.Context(), viewer.UserID, moduleapi.PermOpenAnyChat) {
			writeJSONError(w, http.StatusForbidden, "forbidden", "only people who may open anyone's chats see someone else's inbox")
			return
		}
	}
	writeJSON(w, h.inboxService().For(r.Context(), owner, viewer))
}

// inboxService is the wired Service, or core's five buckets over this handler's stores.
func (h *deps) inboxService() *inbox.Service {
	if h.inbox != nil {
		return h.inbox
	}
	return inbox.New(inbox.Config{K8s: h.k8s, Namespace: h.namespace, Items: h.items})
}

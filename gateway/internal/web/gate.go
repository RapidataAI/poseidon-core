package web

import (
	"context"
	"log/slog"
	"net/http"
	"strings"

	"github.com/RapidataAI/poseidon-core/gateway/internal/access"
	"github.com/RapidataAI/poseidon-core/gateway/internal/chatstore"
)

type grantKey struct{}
type chatRecordKey struct{}

type cachedChat struct {
	routeID string
	rec     chatstore.ChatRecord
}

func chatFrom(ctx context.Context, routeID string) (chatstore.ChatRecord, bool) {
	c, ok := ctx.Value(chatRecordKey{}).(cachedChat)
	if !ok || c.routeID != strings.TrimSpace(routeID) {
		return chatstore.ChatRecord{}, false
	}
	return c.rec, true
}

func (h *sessionsHandler) chatRecord(ctx context.Context, routeID string) (chatstore.ChatRecord, bool, error) {
	if rec, ok := chatFrom(ctx, routeID); ok {
		return rec, true, nil
	}
	return h.chatStore.ChatByRouteID(ctx, routeID)
}

// grantFrom is the caller's grant the session or chat gate stored; Denied when none did.
func grantFrom(ctx context.Context) access.Grant {
	if g, ok := ctx.Value(grantKey{}).(access.Grant); ok {
		return g
	}
	return access.Denied
}

func writeNoAccess(w http.ResponseWriter, what string) {
	writeJSONError(w, http.StatusForbidden, "no_access",
		"you don't have access to this "+what+" — ask its owner to share it with you")
}

func writeViewOnly(w http.ResponseWriter, what string) {
	writeJSONError(w, http.StatusForbidden, "view_only",
		"you can view this "+what+" but not change it — fork it to continue in your own session")
}

// viewerChatVerbs change only the viewer's own unread state or sidebar list.
var viewerChatVerbs = map[string]bool{"read": true, "list": true}

// viewerMay is what a viewer may send: a read, or one of viewerChatVerbs on a chat ("" on a session).
func viewerMay(r *http.Request, chatVerb string) bool {
	return r.Method == http.MethodGet || r.Method == http.MethodHead || viewerChatVerbs[chatVerb]
}

// gateSkips is what gateVessel lets through without a grant: a module's ungated action, whose
// handler decides who may act.
func (h *sessionsHandler) gateSkips(r *http.Request, verb string) bool {
	if r.Method != http.MethodPost {
		return false
	}
	route, ok := h.ext.Action(verb)
	if !ok || route.Handle == nil || route.Off != "" {
		return false
	}
	return route.Ungated
}

// gateVessel serves /api/sessions/{id}/… only to someone with a grant on vessel id. An unknown
// id passes through so the handler answers its own 404.
func (h *sessionsHandler) gateVessel(w http.ResponseWriter, r *http.Request, name string) (*http.Request, bool) {
	g, found, err := h.access.Vessel(r.Context(), callerID(r), name)
	if err != nil {
		slog.ErrorContext(r.Context(), "access: vessel check failed", "vessel", name, "err", err)
		writeJSONError(w, http.StatusInternalServerError, "internal", "failed to check access")
		return r, false
	}
	if !found {
		return r, true
	}
	if !g.Allowed() {
		writeNoAccess(w, "session")
		return r, false
	}
	if !g.Writes() && !viewerMay(r, "") {
		writeViewOnly(w, "session")
		return r, false
	}
	return r.WithContext(context.WithValue(r.Context(), grantKey{}, g)), true
}

// chatVerb is the first segment of a chat's subpath, the verb a module's chat action serves.
func chatVerb(sub string) string {
	verb, _, _ := strings.Cut(sub, "/")
	return verb
}

// chatCollectionRoutes are the literal /api/chats/<segment> routes that name no chat.
var chatCollectionRoutes = map[string]bool{"search": true, "images": true}

// gateChat serves /api/chats/{id}/… only to someone with a grant on the chat.
func (h *sessionsHandler) gateChat(w http.ResponseWriter, r *http.Request) (*http.Request, bool) {
	id, sub, _ := strings.Cut(strings.Trim(strings.TrimPrefix(r.URL.Path, "/api/chats"), "/"), "/")
	if id == "" || chatCollectionRoutes[id] || isAccessRequest(r, sub) {
		return r, true
	}
	ctx := r.Context()
	rec, found, err := h.chatStore.ChatByRouteID(ctx, id)
	if err != nil {
		slog.ErrorContext(ctx, "access: chat lookup failed", "chat", id, "err", err)
		writeJSONError(w, http.StatusInternalServerError, "internal", "failed to check access")
		return r, false
	}
	if !found {
		return r, true
	}
	check := h.access.Chat
	if r.Method == http.MethodPost && sub == "list" {
		check = h.access.ChatFresh
	}
	g, err := check(ctx, callerID(r), rec)
	if err != nil {
		slog.ErrorContext(ctx, "access: chat check failed", "chat", id, "err", err)
		writeJSONError(w, http.StatusInternalServerError, "internal", "failed to check access")
		return r, false
	}
	if !g.Allowed() {
		writeNoAccess(w, "chat")
		return r, false
	}
	if !g.Writes() && !viewerMay(r, sub) && !h.moduleChatVerb(chatVerb(sub)) {
		writeViewOnly(w, "chat")
		return r, false
	}
	ctx = context.WithValue(ctx, grantKey{}, g)
	ctx = context.WithValue(ctx, chatRecordKey{}, cachedChat{routeID: strings.TrimSpace(id), rec: rec})
	return r.WithContext(ctx), true
}

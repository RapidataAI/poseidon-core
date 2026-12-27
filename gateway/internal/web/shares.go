package web

import (
	"cmp"
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/RapidataAI/poseidon-core/gateway/internal/access"
	"github.com/RapidataAI/poseidon-core/gateway/internal/auth"
	"github.com/RapidataAI/poseidon-core/gateway/internal/chatstore"
)

// shareRecipientsResponse lists who may open a chat besides its author, its visibility, and, for an
// author who is the live owner of its host vessel, what sharing it does to that vessel.
type shareRecipientsResponse struct {
	Items        []shareRecipient  `json:"items"`
	Visibility   string            `json:"visibility"`
	Vessel       *shareVesselState `json:"vessel"`
	VesselPeople []userSummary     `json:"vesselPeople,omitempty"`
	// HostOwner is the host vessel's CR owner when that is not the chat's author: they open the chat too.
	HostOwner *userSummary `json:"hostOwner,omitempty"`
	// VesselUnknown: the author's vessel state failed to load, so Vessel's nil does not mean unshared.
	VesselUnknown bool `json:"vesselUnknown,omitempty"`
	// InheritsFrom is the listed ancestor whose shares this unlisted chat inherits.
	InheritsFrom *chatLink `json:"inheritsFrom,omitempty"`
}

type chatLink struct {
	ID    string `json:"id"`
	Title string `json:"title"`
}

type shareRecipient struct {
	ID       string       `json:"id"`
	Email    string       `json:"email"`
	Name     string       `json:"name"`
	Role     string       `json:"role"`
	Via      string       `json:"via"`
	SharedBy *userSummary `json:"sharedBy,omitempty"`
	SharedAt string       `json:"sharedAt,omitempty"`
}

type shareVesselState struct {
	Name         string `json:"name"`
	Shared       bool   `json:"shared"`
	ChildVessels int    `json:"childVessels"`
}

// shareChatRequest is the POST /api/chats/{id}/shares body: the teammate's users.id and their role.
type shareChatRequest struct {
	UserID string `json:"userId"`
	// Role is "viewer" or "collaborator"; omitted, a new share is a viewer and an existing one keeps its role.
	Role string `json:"role,omitempty"`
}

// visibilityRequest is the PUT /api/chats/{id}/visibility body.
type visibilityRequest struct {
	Visibility string `json:"visibility"`
}

// listChatShares serves GET /api/chats/{id}/shares — who this chat is shared with. Anyone with
// access may read it; the vessel part only an author who is its host vessel's live owner.
func (h *sessionsHandler) listChatShares(w http.ResponseWriter, r *http.Request, routeID string) {
	user, ok := requireUser(w, r)
	if !ok {
		return
	}
	h.writeShareRecipients(w, r, routeID, user.ID)
}

// shareChat serves POST /api/chats/{id}/shares — share a chat with one teammate.
// Author-only (enforced in the store): a chat that doesn't exist or isn't the
// caller's is a 404, so a non-author can't probe which chats exist. Returns the
// refreshed recipient list so the drawer updates in one round-trip.
func (h *sessionsHandler) shareChat(w http.ResponseWriter, r *http.Request, routeID string) {
	ctx := r.Context()
	user, ok := requireUser(w, r)
	if !ok {
		return
	}
	var req shareChatRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "bad_request", "invalid JSON body")
		return
	}
	target := strings.TrimSpace(req.UserID)
	if target == "" {
		writeJSONError(w, http.StatusBadRequest, "bad_request", "a target userId is required")
		return
	}
	role := req.Role
	if role != "" && role != chatstore.ShareCollaborator && role != chatstore.ShareViewer {
		writeJSONError(w, http.StatusBadRequest, "bad_request", `role must be "viewer" or "collaborator"`)
		return
	}
	ok, err := h.chatStore.ShareChatWith(ctx, routeID, user.ID, target, role)
	if err != nil {
		slog.ErrorContext(ctx, "shares: share failed", "chat", routeID, "error", err)
		http.Error(w, "failed to share chat", http.StatusInternalServerError)
		return
	}
	if !ok {
		http.Error(w, "chat not found", http.StatusNotFound)
		return
	}
	h.writeShareRecipients(w, r, routeID, user.ID)
}

// unshareChat serves DELETE /api/chats/{id}/shares/{user} — revoke one teammate's access by
// users.id. Author-only (store-enforced); a non-author or missing chat is a 404. Returns the refreshed list.
func (h *sessionsHandler) unshareChat(w http.ResponseWriter, r *http.Request, routeID, targetID string) {
	ctx := r.Context()
	user, ok := requireUser(w, r)
	if !ok {
		return
	}
	ok, _, err := h.chatStore.UnshareChatWith(ctx, routeID, user.ID, targetID)
	if err != nil {
		slog.ErrorContext(ctx, "shares: unshare failed", "chat", routeID, "error", err)
		http.Error(w, "failed to unshare chat", http.StatusInternalServerError)
		return
	}
	if !ok {
		http.Error(w, "chat not found", http.StatusNotFound)
		return
	}
	h.writeShareRecipients(w, r, routeID, user.ID)
}

// addChatToList serves POST /api/chats/{id}/list — the self-service "Add to my
// list" action a non-owner sees when they open a chat by link. It pulls the
// chat into the caller's own sidebar feed (a self-directed share), the inverse
// of shareChat's owner-pushes-to-teammate flow. NOT author-gated: anyone with access
// may add it. A chat that doesn't exist is a 404; the author's own
// chat is a successful no-op (already listed). Returns 204 — the frontend
// invalidates its chat + sidebar queries to reflect the add.
func (h *sessionsHandler) addChatToList(w http.ResponseWriter, r *http.Request, routeID string) {
	ctx := r.Context()
	user, ok := requireUser(w, r)
	if !ok {
		return
	}
	rec, found, err := h.chatRecord(ctx, routeID)
	if err != nil {
		slog.ErrorContext(ctx, "shares: add to list failed", "chat", routeID, "error", err)
		http.Error(w, "failed to add chat", http.StatusInternalServerError)
		return
	}
	if !found {
		http.Error(w, "chat not found", http.StatusNotFound)
		return
	}
	ok, err = h.chatStore.AddChatToOwnList(ctx, routeID, rec.Visibility, user.ID)
	if err != nil {
		slog.ErrorContext(ctx, "shares: add to list failed", "chat", routeID, "error", err)
		http.Error(w, "failed to add chat", http.StatusInternalServerError)
		return
	}
	if !ok {
		http.Error(w, "chat not found", http.StatusNotFound)
		return
	}
	slog.InfoContext(ctx, "added chat to own list", "chat", routeID)
	w.WriteHeader(http.StatusNoContent)
}

// removeChatFromList serves DELETE /api/chats/{id}/list — the inverse of
// addChatToList: it takes a chat the caller doesn't own back out of their
// sidebar feed by dropping their own share row. Deliberately NOT the generic
// DELETE /api/chats/{id}, which archives the conversation and tears its pod
// down when the caller *is* the author — a "remove from my list" control must
// not be one ownership check away from ending someone else's session.
// Idempotent (204 whether or not a share row existed); an unknown chat is a 404,
// and the author's own chat is a 409 — it's listed by authorship, so deleting it
// is the only way out.
func (h *sessionsHandler) removeChatFromList(w http.ResponseWriter, r *http.Request, routeID string) {
	ctx := r.Context()
	user, ok := requireUser(w, r)
	if !ok {
		return
	}
	found, isAuthor, err := h.chatStore.RemoveChatFromOwnList(ctx, routeID, user.ID)
	if err != nil {
		slog.ErrorContext(ctx, "shares: remove from list failed", "chat", routeID, "error", err)
		http.Error(w, "failed to remove chat", http.StatusInternalServerError)
		return
	}
	if !found {
		http.Error(w, "chat not found", http.StatusNotFound)
		return
	}
	if isAuthor {
		writeJSONError(w, http.StatusConflict, "chat_owned", "your own chat is always in your list — delete it instead")
		return
	}
	slog.InfoContext(ctx, "removed chat from own list", "chat", routeID)
	w.WriteHeader(http.StatusNoContent)
}

// writeShareRecipients writes the chat's current recipients as the response body — the shared
// tail of shareChat/unshareChat so a mutation returns the new state without a second request.
func (h *sessionsHandler) writeShareRecipients(w http.ResponseWriter, r *http.Request, routeID, callerID string) {
	ctx := r.Context()
	rec, ok := h.loadChat(ctx, w, routeID, "shares: reload recipients failed", "failed to load shares", "chat not found")
	if !ok {
		return
	}
	recips, err := h.chatStore.ListShareRecipients(ctx, rec.ID)
	if err != nil {
		slog.ErrorContext(ctx, "shares: reload recipients failed", "chat", routeID, "error", err)
		http.Error(w, "failed to load shares", http.StatusInternalServerError)
		return
	}
	resp := shareRecipientsResponse{Items: make([]shareRecipient, 0, len(recips)), Visibility: cmp.Or(rec.Visibility, chatstore.VisibilityPrivate)}
	isAuthor := callerID != "" && callerID == rec.AuthorID
	var owners vesselOwners
	if isAuthor {
		owners = h.findVesselOwners(ctx, rec)
		resp.HostOwner = h.describeHostOwner(ctx, rec, owners.host)
		ancestor, found, err := h.chatStore.ListedAccessAncestor(ctx, rec)
		if err != nil {
			slog.ErrorContext(ctx, "shares: read parent chat failed", "chat", rec.ID, "error", err)
			http.Error(w, "failed to load shares", http.StatusInternalServerError)
			return
		}
		if found {
			resp.InheritsFrom = &chatLink{ID: ancestor.ID, Title: chatstore.Label(ancestor.Title)}
		}
	}
	for _, u := range recips {
		if resp.HostOwner != nil && u.ID == resp.HostOwner.ID {
			continue
		}
		item := shareRecipient{ID: u.ID, Email: u.Email, Name: u.Name, Role: u.Role, Via: u.Via}
		if u.SharedBy.ID != "" {
			item.SharedBy = &userSummary{ID: u.SharedBy.ID, Email: u.SharedBy.Email, Name: u.SharedBy.Name}
		}
		if !u.SharedAt.IsZero() {
			item.SharedAt = u.SharedAt.UTC().Format(time.RFC3339)
		}
		resp.Items = append(resp.Items, item)
	}
	switch {
	case !isAuthor:
	case owners.err != nil:
		resp.VesselUnknown = true
	case owners.live == callerID:
		resp.Vessel, resp.VesselPeople, err = h.describeShareVessel(ctx, rec, callerID, recips)
		resp.VesselUnknown = err != nil
	}
	writeJSON(w, resp)
}

// vesselOwners are the owners of a chat's host vessel: host as access.Checker grants it (the CR's
// owner only), live as the vessel's own settings do (the CR's, else the vessels row's once it is gone).
type vesselOwners struct {
	host, live string
	err        error
}

// findVesselOwners reads rec's host vessel owners in one lookup; all empty when it has no vessel.
func (h *sessionsHandler) findVesselOwners(ctx context.Context, rec chatstore.ChatRecord) vesselOwners {
	if rec.Vessel == "" || h.sharedStore == nil {
		return vesselOwners{}
	}
	owner, fromCR, found, err := h.resolveVesselOwner(ctx, rec.Vessel)
	switch {
	case err != nil:
		slog.WarnContext(ctx, "shares: live vessel owner lookup failed", "vessel", rec.Vessel, "err", err)
		return vesselOwners{err: err}
	case !found:
		return vesselOwners{}
	case fromCR:
		return vesselOwners{host: owner, live: owner}
	}
	return vesselOwners{live: owner}
}

// describeHostOwner is hostOwner as the response names it: nil when it is the author or unknown.
func (h *sessionsHandler) describeHostOwner(ctx context.Context, rec chatstore.ChatRecord, hostOwner string) *userSummary {
	if hostOwner == "" || hostOwner == rec.AuthorID {
		return nil
	}
	p, found, err := h.chatStore.UserByID(ctx, hostOwner)
	if err != nil {
		slog.WarnContext(ctx, "shares: host owner lookup failed", "vessel", rec.Vessel, "err", err)
	}
	if err != nil || !found {
		return nil
	}
	return &userSummary{ID: p.ID, Email: p.Email, Name: p.Name}
}

// describeShareVessel is rec's host vessel as its author and live owner sees it in the Share dialog,
// and who else edits on it through other chats; nil when the vessel's owner rows disagree.
func (h *sessionsHandler) describeShareVessel(
	ctx context.Context, rec chatstore.ChatRecord, callerID string, recips []chatstore.ShareRecipient,
) (*shareVesselState, []userSummary, error) {
	st, err := h.sharedStore.VesselSharedPolicyState(ctx, rec.Vessel, callerID)
	if err != nil {
		slog.ErrorContext(ctx, "shares: read vessel shared state failed", "vessel", rec.Vessel, "error", err)
		return nil, nil, err
	}
	if st.VesselOwnerMismatch {
		return nil, nil, nil
	}
	children, err := h.chatStore.ChildVessels(ctx, rec)
	if err != nil {
		slog.ErrorContext(ctx, "shares: list child vessels failed", "chat", rec.ID, "error", err)
		return nil, nil, err
	}
	grantees, err := h.chatStore.VesselGrantees(ctx, rec.Vessel)
	if err != nil {
		slog.ErrorContext(ctx, "shares: list vessel grantees failed", "vessel", rec.Vessel, "error", err)
		return nil, nil, err
	}
	listed := map[string]bool{callerID: true, rec.AuthorID: true}
	for _, u := range recips {
		if u.Role == chatstore.ShareCollaborator {
			listed[u.ID] = true
		}
	}
	people := make([]userSummary, 0, len(grantees))
	for _, u := range grantees {
		if !listed[u.ID] {
			people = append(people, userSummary{ID: u.ID, Email: u.Email, Name: u.Name})
		}
	}
	vessel := &shareVesselState{Name: rec.Vessel, Shared: st.Shared, ChildVessels: len(children)}
	return vessel, people, nil
}

// setChatVisibility serves PUT /api/chats/{id}/visibility: "org" opens the chat read-only, with
// fork, to everyone sharing its author's email domain; "private" closes it again. Managers only.
func (h *sessionsHandler) setChatVisibility(w http.ResponseWriter, r *http.Request, routeID string) {
	ctx := r.Context()
	rec, found, err := h.chatRecord(ctx, routeID)
	if err != nil {
		slog.ErrorContext(ctx, "shares: set visibility failed", "chat", routeID, "error", err)
		http.Error(w, "failed to change visibility", http.StatusInternalServerError)
		return
	}
	if !found {
		http.Error(w, "chat not found", http.StatusNotFound)
		return
	}
	if !grantFrom(ctx).Manages() {
		writeJSONError(w, http.StatusForbidden, "not_owner", "only the chat's owner can change who may view it")
		return
	}
	target, err := h.chatStore.ShareTarget(ctx, rec)
	if err != nil {
		slog.ErrorContext(ctx, "shares: set visibility failed", "chat", routeID, "error", err)
		http.Error(w, "failed to change visibility", http.StatusInternalServerError)
		return
	}
	if user := auth.UserFromContext(ctx); target.ID != rec.ID && grantFrom(ctx) != access.Admin && (user == nil || user.ID != rec.AuthorID) {
		writeJSONError(w, http.StatusForbidden, "not_owner", "only the chat's owner can change who may view it")
		return
	}
	var req visibilityRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "bad_request", "invalid JSON body")
		return
	}
	if req.Visibility != chatstore.VisibilityPrivate && req.Visibility != chatstore.VisibilityOrg {
		writeJSONError(w, http.StatusBadRequest, "bad_request", `visibility must be "private" or "org"`)
		return
	}
	if err := h.chatStore.SetChatVisibility(ctx, target.ID, req.Visibility); err != nil {
		slog.ErrorContext(ctx, "shares: set visibility failed", "chat", routeID, "error", err)
		http.Error(w, "failed to change visibility", http.StatusInternalServerError)
		return
	}
	slog.InfoContext(ctx, "chat visibility changed", "chat", target.ID, "visibility", req.Visibility)
	w.WriteHeader(http.StatusNoContent)
}

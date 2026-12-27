package agentapi

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/url"
	"strings"

	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"
	"github.com/RapidataAI/poseidon-core/gateway/internal/chatstore"
	"github.com/RapidataAI/poseidon-core/gateway/internal/prlink"
	"github.com/RapidataAI/poseidon-core/gateway/internal/vessel"
	"github.com/RapidataAI/poseidon-core/pkg/sharedpolicy"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// Openings of the prompts prlink injects on PR events, whose echo isRelayPromptEcho drops.
const (
	reviewPostedOpening         = prlink.ReviewPostedOpening
	readyForReviewOpening       = prlink.ReadyForReviewOpening
	commentPostedOpening        = prlink.CommentPostedOpening
	prMergedOpening             = prlink.MergedOpening
	watchedReviewPostedOpening  = prlink.WatchedReviewPostedOpening
	watchedCommentPostedOpening = prlink.WatchedCommentPostedOpening
	watchedPRMergedOpening      = prlink.WatchedMergedOpening
	watchedPRClosedOpening      = prlink.WatchedClosedOpening
)

// PRHandler links a self-reported PR to the calling vessel (POST) or unlinks one (DELETE).
type PRHandler struct {
	Router *vessel.Router
	// Linked hears every PR linked here; nil skips.
	Linked prlink.LinkedPublisher
	// Chats resolves the chat a DELETE names; nil limits an unlink to the calling chat.
	Chats PRChats
	// Opener names the provider a link without one is recorded under; events match providers exactly.
	Opener PROpener
}

// PRChats is the chat lookup a PR link/unlink needs; *chatstore.Store is one.
type PRChats interface {
	ChatBySourceKey(ctx context.Context, source, externalKey string) (chatstore.ChatRecord, bool, error)
	ChatByRouteID(ctx context.Context, routeID string) (chatstore.ChatRecord, bool, error)
}

// PRRequest is the JSON body for a vessel self-reporting a PR it opened.
type PRRequest struct {
	Provider   string `json:"provider,omitempty"`
	Repo       string `json:"repo"`   // "owner/name" or "group/subgroup/name"
	Branch     string `json:"branch"` // head branch, optional
	Number     int    `json:"number"`
	URL        string `json:"url"`        // optional
	Draft      bool   `json:"draft"`      // opened as a draft
	SessionKey string `json:"sessionKey"` // per-chat session that opened the PR, optional
}

// HandlePR implements POST /agent/pr (self-reported, unverified link) and DELETE /agent/pr (unlink).
func (h *PRHandler) HandlePR(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodDelete {
		h.handleUnlink(w, r)
		return
	}
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	v := VesselFromContext(r.Context())
	if v == nil {
		http.Error(w, "unauthenticated", http.StatusUnauthorized)
		return
	}

	var req PRRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "invalid JSON body", http.StatusBadRequest)
		return
	}
	req.Provider = strings.TrimSpace(req.Provider)
	if req.Provider == "" && h.Opener != nil {
		req.Provider = h.Opener.Provider().ID
	}
	req.Repo = strings.TrimSpace(req.Repo)
	if req.Repo == "" || req.Number <= 0 {
		http.Error(w, "repo and a positive number are required", http.StatusBadRequest)
		return
	}
	if _, ok := parsePRRepo(req.Repo); !ok {
		http.Error(w, "repo must be owner/name or group/subgroup/name", http.StatusBadRequest)
		return
	}
	req.SessionKey = strings.TrimSpace(req.SessionKey)
	if _, _, ok := chatSourceKey(v, req.SessionKey); req.SessionKey != "" && !ok {
		http.Error(w, "unknown sessionKey for this vessel", http.StatusBadRequest)
		return
	}
	req.URL = strings.TrimSpace(req.URL)
	if req.URL != "" && !h.validPRURL(req.Provider, req.URL) {
		http.Error(w, "url must be an https:// link on the version-control host", http.StatusBadRequest)
		return
	}
	cands, err := prlink.Candidates(r.Context(), h.Router, req.Repo)
	if err != nil {
		slog.WarnContext(r.Context(), "pr: candidate lookup failed", "vessel", v.Name, "repo", req.Repo, "err", err)
		http.Error(w, "failed to link PR", http.StatusInternalServerError)
		return
	}
	if holder := prlink.MatchTarget(cands, req.Provider, req.Repo, req.Number).Vessel; holder != "" && holder != v.Name {
		if !SharedPolicyFromContext(r.Context()).Allowed(sharedpolicy.CapOtherSessions) {
			http.Error(w, "this vessel is shared with another person, so it may not take over another session's PR",
				http.StatusForbidden)
			return
		}
		if !h.ownerHolds(r.Context(), v, holder) {
			http.Error(w, "another person's session already tracks this PR", http.StatusConflict)
			return
		}
	}

	linkReq := prlink.Request{
		Provider:   req.Provider,
		Repo:       req.Repo,
		Branch:     req.Branch,
		Number:     req.Number,
		URL:        req.URL,
		Draft:      req.Draft,
		SessionKey: req.SessionKey,
		Verified:   false,
	}
	if err := prlink.LinkVessel(r.Context(), h.Router, h.Linked, v, linkReq); err != nil {
		http.Error(w, "failed to link PR", http.StatusInternalServerError)
		return
	}
	// If another session still wins MatchTarget (e.g. a server-verified owner), subscribe as a watcher too.
	if updated, cerr := prlink.Candidates(r.Context(), h.Router, req.Repo); cerr == nil {
		owner := prlink.MatchTarget(updated, req.Provider, req.Repo, req.Number)
		if owner.Vessel != "" && (owner.Vessel != v.Name || owner.SessionKey != req.SessionKey) {
			if _, werr := prlink.WatchVessel(r.Context(), h.Router, nil, v, prlink.WatchRequest{
				Provider: req.Provider, Repo: req.Repo, Number: req.Number, URL: req.URL, SessionKey: req.SessionKey,
			}); werr != nil {
				slog.WarnContext(r.Context(), "pr: auto-watch after link failed",
					"vessel", v.Name, "repo", req.Repo, "number", req.Number, "err", werr)
			}
		}
	}
	w.WriteHeader(http.StatusNoContent)
}

// ownerHolds reports whether holder, a vessel tracking the PR, belongs to v's owner (from its CR, or its
// row once the CR is gone), so v may take the link over.
func (h *PRHandler) ownerHolds(ctx context.Context, v *poseidonv1alpha1.Vessel, holder string) bool {
	var hv poseidonv1alpha1.Vessel
	err := h.Router.K8s.Get(ctx, client.ObjectKey{Namespace: h.Router.Namespace, Name: holder}, &hv)
	if err == nil {
		return vessel.SameOwner(v.Spec.OwnerID, hv.Spec.OwnerID)
	}
	rows, ok := h.Chats.(interface {
		VesselOwnerID(ctx context.Context, name string) (string, bool, error)
	})
	if !apierrors.IsNotFound(err) || !ok {
		return false
	}
	owner, found, err := rows.VesselOwnerID(ctx, holder)
	return err == nil && found && vessel.SameOwner(v.Spec.OwnerID, owner)
}

// validPRURL accepts an https URL, on the opener's host when the link is recorded under that opener.
func (h *PRHandler) validPRURL(provider, raw string) bool {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil {
		return false
	}
	if h.Opener == nil {
		return true
	}
	info := h.Opener.Provider()
	host := normalizeVCSHost(info.ID, info.Host)
	return host == "" || !strings.EqualFold(provider, info.ID) || strings.EqualFold(u.Host, host)
}

// PRUnlinkRequest is DELETE /agent/pr's body.
type PRUnlinkRequest struct {
	Provider string `json:"provider,omitempty"`
	Repo     string `json:"repo"`
	Number   int    `json:"number"`
	Chat     string `json:"chat"`
}

const maxChatDepth = 32

func (h *PRHandler) handleUnlink(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	v := VesselFromContext(ctx)
	if v == nil {
		http.Error(w, "unauthenticated", http.StatusUnauthorized)
		return
	}
	var req PRUnlinkRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "invalid JSON body", http.StatusBadRequest)
		return
	}
	req.Provider = strings.TrimSpace(req.Provider)
	req.Repo, req.Chat = strings.TrimSpace(req.Repo), strings.TrimSpace(req.Chat)
	if req.Repo == "" || req.Number <= 0 {
		http.Error(w, "repo and a positive number are required", http.StatusBadRequest)
		return
	}
	vesselName, sessionKey := v.Name, strings.TrimSpace(r.Header.Get(SessionHeader))
	if req.Chat != "" {
		target, status, msg := h.descendantChat(ctx, v, sessionKey, req.Chat)
		if status != 0 {
			http.Error(w, msg, status)
			return
		}
		vesselName, sessionKey = chatHostSession(target)
		if vesselName == "" {
			http.Error(w, "that chat has no vessel", http.StatusNotFound)
			return
		}
		if vesselName != v.Name && !SharedPolicyFromContext(ctx).Allowed(sharedpolicy.CapOtherSessions) {
			http.Error(w, "this vessel is shared with another person, so it may not unlink another session's PR",
				http.StatusForbidden)
			return
		}
	}
	found, err := prlink.Unlink(ctx, h.Router, vesselName, sessionKey, req.Provider, req.Repo, req.Number)
	if err != nil {
		slog.WarnContext(ctx, "pr: unlink failed", "vessel", vesselName, "provider", req.Provider, "repo", req.Repo, "number", req.Number, "err", err)
		http.Error(w, "failed to unlink PR", http.StatusInternalServerError)
		return
	}
	if !found {
		http.Error(w, "that chat has no such PR linked", http.StatusNotFound)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h *PRHandler) descendantChat(ctx context.Context, v *poseidonv1alpha1.Vessel, sessionKey, routeID string) (chatstore.ChatRecord, int, string) {
	if h.Chats == nil {
		return chatstore.ChatRecord{}, http.StatusServiceUnavailable, "chat store unavailable"
	}
	source, key, ok := chatSourceKey(v, sessionKey)
	if !ok {
		return chatstore.ChatRecord{}, http.StatusForbidden, "the calling session has no chat"
	}
	caller, ok, err := h.Chats.ChatBySourceKey(ctx, source, key)
	if err != nil {
		return chatstore.ChatRecord{}, http.StatusInternalServerError, "failed to load the calling chat"
	}
	if !ok {
		return chatstore.ChatRecord{}, http.StatusForbidden, "the calling session has no chat"
	}
	target, ok, err := h.Chats.ChatByRouteID(ctx, routeID)
	if err != nil {
		return chatstore.ChatRecord{}, http.StatusInternalServerError, "failed to load the chat"
	}
	if !ok {
		return chatstore.ChatRecord{}, http.StatusNotFound, "no such chat"
	}
	for cur, depth := target, 0; depth <= maxChatDepth; depth++ {
		if cur.ID == caller.ID {
			return target, 0, ""
		}
		if cur.ParentChatID == "" || cur.AuthorID != caller.AuthorID {
			break
		}
		if cur, ok, err = h.Chats.ChatByRouteID(ctx, cur.ParentChatID); err != nil {
			return chatstore.ChatRecord{}, http.StatusInternalServerError, "failed to load a parent chat"
		} else if !ok {
			break
		}
	}
	return chatstore.ChatRecord{}, http.StatusForbidden, "only the calling chat or one below it"
}

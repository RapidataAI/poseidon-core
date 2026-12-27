package agentapi

import (
	"encoding/json"
	"log/slog"
	"net/http"
	"strings"

	"github.com/RapidataAI/poseidon-core/gateway/internal/prlink"
)

// PRWatchRequest is the JSON body for POST/DELETE /agent/pr/watch.
type PRWatchRequest struct {
	Provider   string `json:"provider,omitempty"`
	Repo       string `json:"repo"`
	Number     int    `json:"number"`
	URL        string `json:"url,omitempty"`
	SessionKey string `json:"sessionKey,omitempty"`
}

// PRWatchResponse reports the watch state after POST /agent/pr/watch.
type PRWatchResponse struct {
	Repo         string `json:"repo"`
	Number       int    `json:"number"`
	URL          string `json:"url,omitempty"`
	Watching     bool   `json:"watching"`
	AlreadyOwner bool   `json:"alreadyOwner,omitempty"`
}

// HandleWatch implements POST /agent/pr/watch (subscribe) and DELETE /agent/pr/watch (unsubscribe).
func (h *PRHandler) HandleWatch(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodPost:
		h.handleWatchAdd(w, r)
	case http.MethodDelete:
		h.handleWatchDelete(w, r)
	default:
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	}
}

func (h *PRHandler) handleWatchAdd(w http.ResponseWriter, r *http.Request) {
	v := VesselFromContext(r.Context())
	if v == nil {
		http.Error(w, "unauthenticated", http.StatusUnauthorized)
		return
	}
	var req PRWatchRequest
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
	if req.SessionKey == "" {
		req.SessionKey = strings.TrimSpace(r.Header.Get(SessionHeader))
	}
	if _, _, ok := chatSourceKey(v, req.SessionKey); req.SessionKey != "" && !ok {
		http.Error(w, "unknown sessionKey for this vessel", http.StatusBadRequest)
		return
	}
	req.URL = strings.TrimSpace(req.URL)
	if req.URL != "" && !h.validPRURL(req.Provider, req.URL) {
		http.Error(w, "url must be an https:// link on the version-control host", http.StatusBadRequest)
		return
	}

	res, err := prlink.WatchVessel(r.Context(), h.Router, h.Linked, v, prlink.WatchRequest{
		Provider:   req.Provider,
		Repo:       req.Repo,
		Number:     req.Number,
		URL:        req.URL,
		SessionKey: req.SessionKey,
	})
	if err != nil {
		slog.WarnContext(r.Context(), "pr-watch: subscribe failed",
			"vessel", v.Name, "repo", req.Repo, "number", req.Number, "err", err)
		http.Error(w, "failed to watch PR", http.StatusInternalServerError)
		return
	}
	writeJSON(w, http.StatusOK, PRWatchResponse{
		Repo:         req.Repo,
		Number:       req.Number,
		URL:          res.URL,
		Watching:     res.Watching,
		AlreadyOwner: res.AlreadyOwner,
	})
}

func (h *PRHandler) handleWatchDelete(w http.ResponseWriter, r *http.Request) {
	v := VesselFromContext(r.Context())
	if v == nil {
		http.Error(w, "unauthenticated", http.StatusUnauthorized)
		return
	}
	var req PRWatchRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "invalid JSON body", http.StatusBadRequest)
		return
	}
	req.Provider = strings.TrimSpace(req.Provider)
	req.Repo = strings.TrimSpace(req.Repo)
	if req.Repo == "" || req.Number <= 0 {
		http.Error(w, "repo and a positive number are required", http.StatusBadRequest)
		return
	}
	req.SessionKey = strings.TrimSpace(req.SessionKey)
	if req.SessionKey == "" {
		req.SessionKey = strings.TrimSpace(r.Header.Get(SessionHeader))
	}
	if _, _, ok := chatSourceKey(v, req.SessionKey); req.SessionKey != "" && !ok {
		http.Error(w, "unknown sessionKey for this vessel", http.StatusBadRequest)
		return
	}

	found, err := prlink.UnwatchVessel(r.Context(), h.Router, v.Name, req.SessionKey, req.Provider, req.Repo, req.Number)
	if err != nil {
		slog.WarnContext(r.Context(), "pr-watch: unsubscribe failed",
			"vessel", v.Name, "repo", req.Repo, "number", req.Number, "err", err)
		http.Error(w, "failed to unwatch PR", http.StatusInternalServerError)
		return
	}
	if !found {
		http.Error(w, "this session is not watching that PR", http.StatusNotFound)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

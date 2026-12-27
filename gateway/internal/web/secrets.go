package web

import (
	"encoding/json"
	"log/slog"
	"net/http"
	"strings"

	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"

	"github.com/RapidataAI/poseidon-core/gateway/internal/secrets"
)

// HandleSecrets routes /api/secrets: GET lists what the caller can see, which value wins and which
// layers they may write; PUT {value} and DELETE /api/secrets/[run/]{org|user}/{name} write one.
func (h *Handler) HandleSecrets(w http.ResponseWriter, r *http.Request) {
	if !h.secrets.Enabled() {
		writeJSONError(w, http.StatusNotFound, "not_found", "secrets are not configured")
		return
	}
	userID := callerID(r)
	if userID == "" {
		writeJSONError(w, http.StatusUnauthorized, "unauthenticated", "sign in to manage secrets")
		return
	}
	ctx := r.Context()
	rest := strings.Trim(strings.TrimPrefix(r.URL.Path, "/api/secrets"), "/")
	if rest == "" {
		if r.Method != http.MethodGet {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		entries, err := h.secrets.List(ctx, userID)
		if err != nil {
			slog.ErrorContext(ctx, "secrets: list failed", "err", err)
			writeJSONError(w, http.StatusInternalServerError, "internal", "failed to list secrets")
			return
		}
		if entries == nil {
			entries = []secrets.Entry{}
		}
		writeJSON(w, map[string]any{"secrets": entries, "writable": h.writableLayers(r, userID)})
		return
	}
	var body struct {
		Value string `json:"value"`
	}
	switch r.Method {
	case http.MethodPut:
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, secrets.MaxValueBytes+4<<10)).Decode(&body); err != nil {
			writeJSONError(w, http.StatusBadRequest, "bad_request", "want JSON {value}")
			return
		}
	case http.MethodDelete:
	default:
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	layer, name, err := secrets.SplitPath(rest, userID)
	if err == nil {
		err = h.secrets.Authorize(ctx, userID, layer)
	}
	var hint string
	if err == nil {
		if r.Method == http.MethodPut {
			hint, err = h.secrets.Set(ctx, layer, name, body.Value, userID)
		} else {
			err = h.secrets.Delete(ctx, layer, name)
		}
	}
	if err != nil {
		status, public := secrets.HTTPStatus(err)
		if !public {
			slog.ErrorContext(ctx, "secrets: write failed", "err", err)
			writeJSONError(w, status, "internal", "failed to write the secret")
			return
		}
		writeJSONError(w, status, secretErrCodes[status], err.Error())
		return
	}
	slog.InfoContext(ctx, "secrets: updated", "by", userID, "method", r.Method, "layer", layer.String(),
		"target", layer.Target(), "name", name)
	writeJSON(w, map[string]string{"hint": hint})
}

// writableLayers is what the add form offers: the caller's own layer, and the org for an admin.
func (h *Handler) writableLayers(r *http.Request, userID string) []string {
	out := []string{"user"}
	if h.policy().Can(r.Context(), userID, moduleapi.PermManageSecrets) {
		out = append(out, "org")
	}
	return out
}

var secretErrCodes = map[int]string{
	http.StatusBadRequest: "bad_request", http.StatusForbidden: "forbidden", http.StatusConflict: "conflict",
}

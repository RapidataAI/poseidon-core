package web

import (
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strings"

	"github.com/RapidataAI/poseidon-core/gateway/internal/auth"
	"github.com/RapidataAI/poseidon-core/gateway/internal/usercreds"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
)

// sharedCredentialsPath is the collection route; a trailing segment names the
// kind ("openrouter"). Reading the status needs no kind — the whole point of
// the read is "what is installed" — so the bare path answers GET.
const sharedCredentialsPath = "/api/shared/credentials"

// HandleSharedCredentials serves the deployment-wide credential slots:
//
//   - GET    /api/shared/credentials              what is installed (masked)
//   - PUT    /api/shared/credentials/{kind}       install or replace a key
//   - DELETE /api/shared/credentials/{kind}       remove it
//
// The read is open to any authenticated user and the writes are not. That split
// is the feature working as designed rather than an oversight: everyone needs to
// know whether a shared key exists (it decides whether they must paste their
// own before starting a session that needs one), and the response carries only a
// four-character hint, never the key. Writing spends org money and is gated on
// moduleapi.CapManageSharedCredentials.
func (h *credentialsHandler) HandleSharedCredentials(w http.ResponseWriter, r *http.Request) {
	if h.userCreds == nil {
		http.Error(w, "credential management is disabled", http.StatusNotImplemented)
		return
	}
	user := auth.UserFromContext(r.Context())
	if user == nil || user.ID == "" {
		http.Error(w, "not authenticated", http.StatusUnauthorized)
		return
	}
	rawKind := strings.Trim(strings.TrimPrefix(r.URL.Path, sharedCredentialsPath), "/")
	if strings.Contains(rawKind, "/") {
		http.NotFound(w, r)
		return
	}

	if r.Method == http.MethodGet {
		if rawKind != "" {
			if _, err := h.userCreds.SharedKind(rawKind); err != nil {
				writeJSONError(w, http.StatusBadRequest, "bad_kind", err.Error())
				return
			}
		}
		h.getSharedCredentials(w, r)
		return
	}
	if r.Method != http.MethodPut && r.Method != http.MethodPost && r.Method != http.MethodDelete {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	if !h.rbacAllowed(r.Context(), moduleapi.CapManageSharedCredentials) {
		writeJSONError(w, http.StatusForbidden, "forbidden",
			"Only an admin may change the shared model credential.")
		return
	}
	k, err := h.userCreds.SharedKind(rawKind)
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, "bad_kind", err.Error())
		return
	}
	if r.Method == http.MethodDelete {
		h.deleteSharedCredential(w, r, user, k.Kind)
		return
	}
	h.putSharedCredential(w, r, user, k.Kind)
}

func (h *credentialsHandler) getSharedCredentials(w http.ResponseWriter, r *http.Request) {
	st, err := h.userCreds.SharedStatus(r.Context())
	if err != nil {
		slog.ErrorContext(r.Context(), "failed to read shared credentials", "error", err)
		http.Error(w, "failed to read shared credentials", http.StatusInternalServerError)
		return
	}
	// Whether the caller may change it travels with the status so the settings
	// page can render the slot read-only rather than offering a control that
	// 403s on submit.
	st["canManage"] = h.rbacAllowed(r.Context(), moduleapi.CapManageSharedCredentials)
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(st)
}

type sharedCredentialRequest struct {
	Token string `json:"token"`
}

func (h *credentialsHandler) putSharedCredential(w http.ResponseWriter, r *http.Request, user *auth.User, kind string) {
	r.Body = http.MaxBytesReader(w, r.Body, maxUserCredsBody)
	var req sharedCredentialRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "invalid request body", http.StatusBadRequest)
		return
	}
	if err := h.userCreds.SetShared(r.Context(), kind, req.Token, user.Email); err != nil {
		if errors.Is(err, usercreds.ErrInvalidToken) || errors.Is(err, usercreds.ErrUnknownKind) || errors.Is(err, usercreds.ErrNotSharable) {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		slog.ErrorContext(r.Context(), "failed to store shared credential", "error", err, "kind", kind)
		http.Error(w, "failed to store shared credential", http.StatusInternalServerError)
		return
	}
	// Logged at info with the actor named: a shared key is the one credential
	// in the system whose change affects people who did not make it, so the
	// audit line is what lets them find out who did.
	slog.InfoContext(r.Context(), "shared credential set", "kind", kind, "actor", user.Email)
	w.WriteHeader(http.StatusNoContent)
}

func (h *credentialsHandler) deleteSharedCredential(w http.ResponseWriter, r *http.Request, user *auth.User, kind string) {
	if err := h.userCreds.DeleteShared(r.Context(), kind); err != nil {
		slog.ErrorContext(r.Context(), "failed to delete shared credential", "error", err, "kind", kind)
		http.Error(w, "failed to delete shared credential", http.StatusInternalServerError)
		return
	}
	slog.InfoContext(r.Context(), "shared credential deleted", "kind", kind, "actor", user.Email)
	w.WriteHeader(http.StatusNoContent)
}

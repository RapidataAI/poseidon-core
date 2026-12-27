package web

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"time"

	"github.com/RapidataAI/poseidon-core/gateway/internal/auth"
	"github.com/RapidataAI/poseidon-core/gateway/internal/extpoints"
	"github.com/RapidataAI/poseidon-core/gateway/internal/usercreds"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
	"github.com/RapidataAI/poseidon-core/pkg/obs"
)

// credentialsHandler owns the /api/user/credentials surface: reading the
// per-user credential status and storing/deleting the individual credential
// slots, plus the deployment-wide shared slots on /api/shared/credentials.
// userCreds is optional; when nil, per-user credentials are disabled.
type credentialsHandler struct {
	*deps
	// ext holds the keys modules add to the status (CredentialsPoint).
	ext *extpoints.Credentials
}

// maxUserCredsBody caps the size of PUT bodies on /api/user/credentials so a
// malformed or malicious client can't force the gateway to buffer an unbounded
// request. A pasted credential is well under 2 KiB; 32 KiB leaves generous headroom.
const maxUserCredsBody = 32 * 1024

// HandleUserCredentials serves GET/PUT/DELETE on /api/user/credentials.
// The route must be mounted behind RequireAuth; an unauthenticated request
// returns 401 since there's no user to scope the Secret to.
func (h *credentialsHandler) HandleUserCredentials(w http.ResponseWriter, r *http.Request) {
	if h.userCreds == nil {
		http.Error(w, "per-user credentials are disabled", http.StatusNotImplemented)
		return
	}
	user := auth.UserFromContext(r.Context())
	if user == nil || user.ID == "" {
		http.Error(w, "not authenticated", http.StatusUnauthorized)
		return
	}
	switch r.Method {
	case http.MethodGet:
		h.getUserCredentials(w, r, user)
	case http.MethodPut, http.MethodPost:
		h.putUserCredentials(w, r, user)
	case http.MethodDelete:
		h.deleteUserCredentials(w, r, user)
	default:
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	}
}

func (h *credentialsHandler) getUserCredentials(w http.ResponseWriter, r *http.Request, user *auth.User) {
	st, err := h.userCreds.Status(r.Context(), user.ID)
	if err != nil {
		slog.ErrorContext(r.Context(), "failed to check user credentials", "error", err)
		http.Error(w, "failed to check credentials", http.StatusInternalServerError)
		return
	}
	extra := h.overlayKeys(r.Context(), viewerFrom(r.Context()))
	e := newJSONObjectEncoder()
	if err := e.writeObject(st, extra); err != nil {
		http.Error(w, "failed to encode credentials", http.StatusInternalServerError)
		return
	}
	e.buf.WriteByte('\n')
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write(e.buf.Bytes())
}

// overlayKeys are the keys each running module's credentials overlay adds for v, encoded.
func (h *credentialsHandler) overlayKeys(ctx context.Context, v moduleapi.Viewer) map[string]json.RawMessage {
	out := map[string]json.RawMessage{}
	for _, ov := range h.ext.Overlays() {
		if !h.opensModule(ctx, v.UserID, ov.Module) {
			continue
		}
		start := time.Now()
		got, timedOut, err := runHookWithTimeout(moduleapi.WithViewer(ctx, v), sessionContributionTimeout, func(octx context.Context) (map[string]any, error) {
			return ov.Overlay.Read(octx, v)
		})
		if err != nil || timedOut {
			outcome := obs.HookError
			if timedOut {
				outcome = obs.HookTimeout
			}
			slog.WarnContext(ctx, "credentials: overlay failed; its keys stay out", "module", ov.Module, "err", err, "timedOut", timedOut)
			h.ext.Metrics().RecordModuleHook(ctx, ov.Module, "credentials_overlay", outcome, time.Since(start))
			continue
		}
		h.ext.Metrics().RecordModuleHook(ctx, ov.Module, "credentials_overlay", obs.HookOK, time.Since(start))
		for k, val := range got {
			if val == nil || !slices.Contains(ov.Overlay.Keys, k) {
				continue
			}
			if enc, err := json.Marshal(val); err == nil {
				out[k] = enc
			}
		}
	}
	return out
}

type putUserCredentialsRequest struct {
	Token string `json:"token"`
	// Kind names a compiled-in module's credential kind ("openrouter"), on or off.
	Kind string `json:"kind,omitempty"`
}

// kindFromRequest resolves a request's credential kind against the declared ones, so a typo can't
// land in the wrong Secret slot.
func (h *credentialsHandler) kindFromRequest(raw string) (string, error) {
	k, err := h.userCreds.Kind(raw)
	if err != nil {
		return "", fmt.Errorf("unknown kind %q", raw)
	}
	return k.Kind, nil
}

func (h *credentialsHandler) putUserCredentials(w http.ResponseWriter, r *http.Request, user *auth.User) {
	r.Body = http.MaxBytesReader(w, r.Body, maxUserCredsBody)
	var req putUserCredentialsRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		slog.WarnContext(r.Context(), "bad body on user credentials PUT", "error", err, "user_id", user.ID)
		http.Error(w, "invalid request body", http.StatusBadRequest)
		return
	}
	kind, err := h.kindFromRequest(req.Kind)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	// Set itself validates the token; ErrInvalidToken / ErrUnknownKind are a 400, anything else a 500.
	if err := h.userCreds.Set(r.Context(), user.ID, kind, req.Token); err != nil {
		if errors.Is(err, usercreds.ErrInvalidToken) || errors.Is(err, usercreds.ErrUnknownKind) {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		slog.ErrorContext(r.Context(), "failed to store user credentials", "error", err, "user_id", user.ID, "kind", kind)
		http.Error(w, "failed to store credentials", http.StatusInternalServerError)
		return
	}
	slog.InfoContext(r.Context(), "user credentials set", "user_id", user.ID, "email", user.Email, "kind", kind)
	w.WriteHeader(http.StatusNoContent)
}

func (h *credentialsHandler) deleteUserCredentials(w http.ResponseWriter, r *http.Request, user *auth.User) {
	kind, err := h.kindFromRequest(r.URL.Query().Get("kind"))
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if err := h.userCreds.Delete(r.Context(), user.ID, kind); err != nil {
		slog.ErrorContext(r.Context(), "failed to delete user credentials", "error", err, "user_id", user.ID, "kind", kind)
		http.Error(w, "failed to delete credentials", http.StatusInternalServerError)
		return
	}
	slog.InfoContext(r.Context(), "user credentials deleted", "user_id", user.ID, "email", user.Email, "kind", kind)
	w.WriteHeader(http.StatusNoContent)
}

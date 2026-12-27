package agentapi

import (
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"strings"

	"github.com/RapidataAI/poseidon-core/gateway/internal/chatstore"
)

// ImageHandler serves the bytes of a chat-pasted image to the agent pod that
// the image was delivered to. It is the in-pod counterpart of the dashboard's
// display-serve path: the operator, draining a QueuedPrompt that carries image
// refs, fetches each image from here into the pod before pasting the prompt.
//
// Trust model: gated by the per-vessel bearer token (registered behind
// Authenticator.Middleware, like every /agent/* endpoint) AND a bound-vessel
// check — the attachment must have been bound to the requesting vessel on send.
// So a compromised pod can fetch only the images delivered to its own vessel,
// never another chat's, even though it holds a valid token.
type ImageHandler struct {
	Store *chatstore.Store
}

// HandleImage implements GET /agent/image/{id}. It returns the raw image bytes
// with the stored content type, or 404 when the attachment doesn't exist or
// isn't bound to the calling vessel.
func (h *ImageHandler) HandleImage(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	v := VesselFromContext(r.Context())
	if v == nil {
		http.Error(w, "unauthenticated", http.StatusUnauthorized)
		return
	}
	if h.Store == nil {
		http.Error(w, "image not found", http.StatusNotFound)
		return
	}

	id := strings.TrimPrefix(r.URL.Path, "/agent/image/")
	if id == "" || strings.Contains(id, "/") {
		http.Error(w, "image not found", http.StatusNotFound)
		return
	}

	att, found, err := h.Store.GetAttachment(r.Context(), id)
	if err != nil {
		slog.ErrorContext(r.Context(), "agent image: load failed", "id", id, "vessel", v.Name, "error", err)
		http.Error(w, "failed to load image", http.StatusInternalServerError)
		return
	}
	// Bound-vessel check: the attachment must belong to the vessel asking for it.
	if !found || att.Vessel != v.Name {
		http.Error(w, "image not found", http.StatusNotFound)
		return
	}

	body, found, err := h.Store.OpenAttachment(r.Context(), att)
	if err != nil {
		slog.ErrorContext(r.Context(), "agent image: open failed", "id", id, "vessel", v.Name, "error", err)
		http.Error(w, "failed to load image", http.StatusInternalServerError)
		return
	}
	if !found {
		http.Error(w, "image not found", http.StatusNotFound)
		return
	}
	defer body.Close()
	mime := att.Mime
	if mime == "" {
		mime = "application/octet-stream"
	}
	w.Header().Set("Content-Type", mime)
	if att.Size >= 0 {
		w.Header().Set("Content-Length", strconv.FormatInt(att.Size, 10))
	}
	w.WriteHeader(http.StatusOK)
	_, _ = io.Copy(w, body)
}

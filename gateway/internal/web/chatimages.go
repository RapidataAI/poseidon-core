package web

import (
	"io"
	"log/slog"
	"mime"
	"net/http"
	"strconv"
	"strings"

	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"
	"github.com/RapidataAI/poseidon-core/gateway/internal/chatstore"
	"github.com/RapidataAI/poseidon-core/gateway/internal/promptimg"
)

// promptImage is one image reference the dashboard sends alongside a prompt: the
// attachment id it got back from the upload, plus the original filename/mime for
// a nicer in-pod filename and transcript label. It is also the upload response.
type promptImage = promptimg.Ref

// buildImageDelivery turns the user's text plus a set of uploaded image
// references into (1) the prompt actually delivered into the agent's tmux
// session — the user's text followed by a note naming each image's in-pod path
// so the agent reads the files — (2) the QueuedImage refs the operator fetches
// the bytes for, and (3) the MsgImage refs persisted on the chat message so the
// transcript can re-render the images. An image-only message (no text) still
// produces a delivered prompt: just the read-these-files note.
func buildImageDelivery(userText string, imgs []promptImage) (string, []poseidonv1alpha1.QueuedImage, []chatstore.MsgImage) {
	delivered, queued := promptimg.Delivery(userText, imgs)
	if len(queued) == 0 {
		return delivered, nil, nil
	}
	stored := make([]chatstore.MsgImage, 0, len(queued))
	for _, img := range imgs {
		if !promptimg.ValidID(img.ID) {
			continue
		}
		stored = append(stored, chatstore.MsgImage{ID: img.ID, Filename: img.Filename, Mime: img.Mime})
	}
	return delivered, queued, stored
}

// uploadChatImage serves POST /api/chats/images — the composer uploads a pasted
// or dropped image up front (before the message is sent), gets back an
// attachment id, and carries it on the eventual prompt. OIDC-gated (it routes
// through HandleChats behind RequireAuth) and stored against the caller's user
// row, unbound to any chat until the message is sent (BindAttachments).
func (h *sessionsHandler) uploadChatImage(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	if h.images == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "chat_unavailable", "image upload is not available in this deployment")
		return
	}
	user, ok := requireUser(w, r)
	if !ok {
		return
	}

	// The upload itself (multipart parse, size cap, mime sniff, store) is the
	// shared image pipeline.
	ref, uerr := h.images.UploadFromRequest(w, r, user.ID)
	if uerr != nil {
		writeJSONError(w, uerr.Status, uerr.Code, uerr.Message)
		return
	}

	slog.InfoContext(ctx, "chat image: uploaded", "id", ref.ID, "mime", ref.Mime)
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusCreated)
	writeJSON(w, ref)
}

// serveChatImage serves GET /api/chats/{id}/images/{attID} — the bytes for an
// image attached to a chat the caller may read, for the transcript to render.
// Read-gated: authorizeChatRead verifies the caller may read the chat, and the
// attachment must be bound to that chat or sent by a message the chat holds a
// copy of (a fork or restore). Anything else is a 404, so an attachment id alone
// never leaks an image across chats.
func (h *sessionsHandler) serveChatImage(w http.ResponseWriter, r *http.Request, chatID, attID string) {
	ctx := r.Context()
	if _, ok := requireUser(w, r); !ok {
		return
	}
	rec, ok := h.loadChat(ctx, w, chatID, "chat image: authorize read failed", "failed to load image", "image not found")
	if !ok {
		return
	}
	chatID = rec.ID

	att, found, err := h.chatStore.GetAttachment(ctx, attID)
	if err != nil {
		slog.ErrorContext(ctx, "chat image: load failed", "att", attID, "error", err)
		http.Error(w, "failed to load image", http.StatusInternalServerError)
		return
	}
	if !found {
		http.Error(w, "image not found", http.StatusNotFound)
		return
	}
	if att.ChatID != chatID {
		shown, err := h.chatStore.ChatShowsAttachment(ctx, chatID, att.ID)
		if err != nil {
			slog.ErrorContext(ctx, "chat image: check copied message failed", "chat", chatID, "att", attID, "error", err)
			http.Error(w, "failed to load image", http.StatusInternalServerError)
			return
		}
		if !shown {
			http.Error(w, "image not found", http.StatusNotFound)
			return
		}
	}

	body, found, err := h.chatStore.OpenAttachment(ctx, att)
	if err != nil {
		slog.ErrorContext(ctx, "chat image: open failed", "att", attID, "error", err)
		http.Error(w, "failed to load image", http.StatusInternalServerError)
		return
	}
	if !found {
		http.Error(w, "image not found", http.StatusNotFound)
		return
	}
	defer body.Close()
	writeAttachmentImage(w, att.Mime, att.Size, body)
}

// mimeOctetStream is the fallback content type for bytes whose format can't be sniffed.
const mimeOctetStream = "application/octet-stream"

const (
	// attachmentCSP keeps an uploaded file opened on its own, an SVG or HTML, from running script in our origin.
	attachmentCSP = "default-src 'none'; style-src 'unsafe-inline'; sandbox"
	// pdfCSP has no sandbox, in which Chrome refuses to start its PDF viewer; a PDF's script stays in the viewer.
	pdfCSP = "default-src 'none'; style-src 'unsafe-inline'"
	// mediaCSP lets the player a browser builds around an opened audio or video file load that file.
	mediaCSP = "default-src 'none'; media-src 'self'; style-src 'unsafe-inline'; sandbox"
)

// attachmentPolicy is the CSP for an attachment of contentType; any type not named keeps the sandbox.
func attachmentPolicy(contentType string) string {
	mediaType, _, err := mime.ParseMediaType(contentType)
	switch {
	case err != nil:
		return attachmentCSP
	case mediaType == "application/pdf":
		return pdfCSP
	case strings.HasPrefix(mediaType, "audio/"), strings.HasPrefix(mediaType, "video/"):
		return mediaCSP
	}
	return attachmentCSP
}

// writeAttachmentImage answers with an uploaded file's bytes as stored, never sniffed into another type.
func writeAttachmentImage(w http.ResponseWriter, contentType string, size int64, body io.Reader) {
	if contentType == "" {
		contentType = mimeOctetStream
	}
	w.Header().Set("Content-Type", contentType)
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Content-Security-Policy", attachmentPolicy(contentType))
	w.Header().Set("Cache-Control", "private, max-age=86400")
	if size >= 0 {
		w.Header().Set("Content-Length", strconv.FormatInt(size, 10))
	}
	w.WriteHeader(http.StatusOK)
	_, _ = io.Copy(w, body)
}

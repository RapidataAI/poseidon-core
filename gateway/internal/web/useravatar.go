package web

import (
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"

	"github.com/RapidataAI/poseidon-core/pkg/avatarimg"
)

// maxAvatarBytes caps a single profile image. Avatars are re-served on every
// board render and live on the users row, so we keep them small — a profile
// picture has no reason to be large.
const maxAvatarBytes = 2 << 20 // 2 MiB

// avatarOwner is one entry in the avatars-presence list: an email the dashboard
// has an avatar for, plus the version it appends to the serve URL to bust the
// browser cache after an upload.
type avatarOwner struct {
	Email   string `json:"email"`
	Version int64  `json:"version"`
}

// uploadUserAvatar serves POST /api/user/avatar — the caller replaces their own
// profile image. OIDC-gated; stored on the caller's user row. 503 when no chat
// store backs the deployment (nowhere durable to put the bytes — the dashboard
// keeps rendering coloured initials).
func (h *sessionsHandler) uploadUserAvatar(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	user, ok := requireUser(w, r)
	if !ok {
		return
	}

	// Cap the body before reading so an oversized upload can't exhaust memory.
	r.Body = http.MaxBytesReader(w, r.Body, maxAvatarBytes+1024)
	if err := r.ParseMultipartForm(maxAvatarBytes + 1024); err != nil {
		if _, ok := errors.AsType[*http.MaxBytesError](err); ok {
			writeJSONError(w, http.StatusRequestEntityTooLarge, "avatar_too_large",
				fmt.Sprintf("image exceeds the %d MiB limit", maxAvatarBytes>>20))
			return
		}
		writeJSONError(w, http.StatusBadRequest, "bad_request", "expected a multipart form upload")
		return
	}
	file, _, err := r.FormFile("file")
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, "bad_request", "expected a multipart 'file' field")
		return
	}
	defer file.Close()

	data, err := io.ReadAll(io.LimitReader(file, maxAvatarBytes+1))
	if err != nil {
		http.Error(w, "failed to read upload", http.StatusInternalServerError)
		return
	}
	if len(data) == 0 {
		writeJSONError(w, http.StatusBadRequest, "empty_image", "the uploaded image is empty")
		return
	}
	if len(data) > maxAvatarBytes {
		writeJSONError(w, http.StatusRequestEntityTooLarge, "avatar_too_large",
			fmt.Sprintf("image exceeds the %d MiB limit", maxAvatarBytes>>20))
		return
	}

	// Sniff the real content type from the bytes rather than trusting the client
	// header — only images are allowed.
	mime := http.DetectContentType(data)
	if !strings.HasPrefix(mime, "image/") {
		writeJSONError(w, http.StatusUnsupportedMediaType, "not_an_image", "only image uploads are accepted")
		return
	}

	// Downscale an oversized upload to the render size so the dashboard shows a
	// crisp avatar instead of the browser harshly downscaling a multi-megapixel
	// original on every card. A small image (or an undecodable format) is stored
	// as uploaded.
	if resized, rmime, changed := avatarimg.Normalize(data); changed {
		data, mime = resized, rmime
	}

	userID := user.ID
	if err := h.chatStore.SetAvatar(ctx, userID, mime, data); err != nil {
		slog.ErrorContext(ctx, "avatar: save failed", "error", err)
		http.Error(w, "failed to store avatar", http.StatusInternalServerError)
		return
	}

	slog.InfoContext(ctx, "avatar: uploaded", "email", user.Email, "mime", mime, "bytes", len(data))
	w.WriteHeader(http.StatusNoContent)
}

// deleteUserAvatar serves DELETE /api/user/avatar — the caller removes their own
// profile image; the dashboard falls back to coloured initials.
func (h *sessionsHandler) deleteUserAvatar(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	user, ok := requireUser(w, r)
	if !ok {
		return
	}
	userID := user.ID
	if err := h.chatStore.ClearAvatar(ctx, userID); err != nil {
		slog.ErrorContext(ctx, "avatar: clear failed", "error", err)
		http.Error(w, "failed to remove avatar", http.StatusInternalServerError)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// listUserAvatars serves GET /api/users/avatars — the emails (+ version) of
// every user with an avatar. The dashboard fetches this once and only renders an
// <img> for those emails, so the common no-avatar case costs no per-card request.
func (h *sessionsHandler) listUserAvatars(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	owners, err := h.chatStore.AvatarOwners(ctx)
	if err != nil {
		slog.ErrorContext(ctx, "avatar: list failed", "error", err)
		http.Error(w, "failed to load avatars", http.StatusInternalServerError)
		return
	}
	items := make([]avatarOwner, 0, len(owners))
	for _, o := range owners {
		items = append(items, avatarOwner{Email: o.Email, Version: o.Version})
	}
	w.Header().Set("Content-Type", "application/json")
	writeJSON(w, struct {
		Items []avatarOwner `json:"items"`
	}{Items: items})
}

// serveUserAvatar serves GET /api/users/avatar?email=<email> — the avatar bytes
// for one user, so the board can render a teammate's avatar on their cards. Any
// authenticated caller may read any user's avatar (it's a profile picture shown
// across the shared board); a missing user / no avatar is a 404 and the
// dashboard falls back to coloured initials.
func (h *sessionsHandler) serveUserAvatar(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	email := strings.TrimSpace(r.URL.Query().Get("email"))
	if email == "" {
		writeJSONError(w, http.StatusBadRequest, "bad_request", "missing email query parameter")
		return
	}
	av, ok, err := h.chatStore.GetAvatarByEmail(ctx, email)
	if err != nil {
		slog.ErrorContext(ctx, "avatar: load failed", "error", err)
		http.Error(w, "failed to load avatar", http.StatusInternalServerError)
		return
	}
	if !ok {
		http.Error(w, "avatar not found", http.StatusNotFound)
		return
	}
	mime := av.Mime
	if mime == "" {
		mime = mimeOctetStream
	}
	w.Header().Set("Content-Type", mime)
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; sandbox")
	// The version is baked into the URL, so a hit is always the right bytes; cache
	// hard and let a new version (new URL) fetch fresh.
	w.Header().Set("Cache-Control", "private, max-age=86400")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(av.Data)
}

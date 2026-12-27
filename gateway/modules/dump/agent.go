package dump

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"image"
	_ "image/gif"  // DecodeConfig for staged images
	_ "image/jpeg" // DecodeConfig for staged images
	_ "image/png"  // DecodeConfig for staged images
	"io"
	"log/slog"
	"mime"
	"net/http"
	"path"
	"strconv"
	"strings"
	"time"

	"github.com/RapidataAI/poseidon-core/pkg/dumpapi"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
)

// DumpHandler serves /agent/dump behind the agent surface's vessel-token auth: a vessel writes,
// lists and deletes only under its owner's prefix ({owner handle}/<path>).
type DumpHandler struct {
	Store Store
	// PublicBaseURL is the origin the serving surface answers on (e.g.
	// https://dump.{baseDomain}); when set, returned URLs are subdomain-style
	// ({base}/{handle}/{path}). Empty falls back to the path mount on GatewayURL.
	PublicBaseURL string
	// GatewayURL is the gateway's own public URL, used to build a path-style
	// serving URL ({gateway}/dump/{handle}/{path}) when PublicBaseURL is unset.
	GatewayURL string
	// Publisher stages ?publish=true images; nil refuses them.
	Publisher *Publisher
	// Notes posts the calling chat's notes; nil posts none.
	Notes *uploadNotes
	// Handle resolves the calling vessel's owner to their handle.
	Handle HandleFunc
	// maxUploadBytes overrides defaultMaxUploadBytes in tests when positive.
	maxUploadBytes int64
}

// DumpResponse is the JSON returned on a successful upload.
type DumpResponse struct {
	URL         string `json:"url"`
	ObjectPath  string `json:"objectPath"`
	Public      bool   `json:"public"`
	Size        int64  `json:"size"`
	ContentType string `json:"contentType,omitempty"`
	// PublishRef is a staged image's reference, pasted verbatim as the image URL of a held write.
	PublishRef string `json:"publishRef,omitempty"`
}

// DumpListResponse is the JSON returned by GET /agent/dump.
type DumpListResponse struct {
	Items []DumpListItem `json:"items"`
	// Truncated marks a listing that hit the limit, so a caller knows to narrow
	// the prefix rather than assuming it saw everything.
	Truncated bool `json:"truncated"`
}

// DumpListItem is one object in a listing. Path is relative to the caller's own
// prefix — the owner segment is implied and never varies, so repeating it in
// every row would only be noise.
type DumpListItem struct {
	Path        string    `json:"path"`
	URL         string    `json:"url"`
	Size        int64     `json:"size"`
	ContentType string    `json:"contentType,omitempty"`
	Public      bool      `json:"public"`
	Updated     time.Time `json:"updated,omitempty"`
}

// defaultListLimit caps a listing that didn't ask for a size. The dump has no
// expiry, so a long-lived prefix grows without bound; a default keeps a curious
// `GET /agent/dump` from spilling thousands of rows into an agent's context.
const (
	defaultListLimit = 200
	maxListLimit     = 1000
	// defaultMaxUploadBytes caps raw and multipart /agent/dump uploads before buffering to /tmp.
	defaultMaxUploadBytes = 2 << 30
	// maxMultipartOverhead leaves room for multipart framing and form fields alongside a staged body.
	maxMultipartOverhead = 1 << 20
)

// ServeHTTP dispatches /agent/dump by method: POST/PUT uploads, GET lists,
// DELETE removes. Every branch derives the object key from the *authenticated
// caller's* owner handle, so the owner scoping is structural — there is no
// request field that can point any of them at another user's prefix.
func (h *DumpHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodPost, http.MethodPut:
		h.HandleUpload(w, r)
	case http.MethodGet:
		h.HandleList(w, r)
	case http.MethodDelete:
		h.HandleDelete(w, r)
	default:
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	}
}

// HandleList implements GET /agent/dump — enumerate the caller's own prefix.
// Optional ?prefix= narrows to a subpath, ?limit= caps the row count.
func (h *DumpHandler) HandleList(w http.ResponseWriter, r *http.Request) {
	prefix, _, ok := h.callerPrefix(w, r)
	if !ok {
		return
	}

	limit := defaultListLimit
	if v := strings.TrimSpace(r.URL.Query().Get("limit")); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n <= 0 {
			http.Error(w, "limit must be a positive integer", http.StatusBadRequest)
			return
		}
		limit = min(n, maxListLimit)
	}

	// The user-facing prefix is relative to the caller's prefix, and it is a string prefix
	// (not a path boundary); clean it by hand so a trailing slash does not append index.html.
	sub := strings.TrimPrefix(path.Clean("/"+r.URL.Query().Get("prefix")), "/")
	if sub == "." {
		sub = ""
	}

	blobs, err := h.Store.List(r.Context(), prefix+"/"+sub, limit+1)
	if err != nil {
		slog.ErrorContext(r.Context(), "dump list: failed", "prefix", prefix+"/"+sub, "err", err)
		http.Error(w, "failed to list objects", http.StatusInternalServerError)
		return
	}
	truncated := len(blobs) > limit
	blobs = blobs[:min(len(blobs), limit)]

	items := make([]DumpListItem, 0, len(blobs))
	for _, b := range blobs {
		items = append(items, DumpListItem{
			Path:        strings.TrimPrefix(b.Key, prefix+"/"),
			URL:         h.servingURL(b.Key),
			Size:        b.Size,
			ContentType: b.ContentType,
			Public:      b.Public,
			Updated:     b.Updated,
		})
	}
	moduleapi.WriteJSONStatus(w, http.StatusOK, DumpListResponse{Items: items, Truncated: truncated})
}

// HandleDelete implements DELETE /agent/dump?path=… — remove one object from the caller's prefix.
func (h *DumpHandler) HandleDelete(w http.ResponseWriter, r *http.Request) {
	prefix, shared, ok := h.callerPrefix(w, r)
	if !ok {
		return
	}
	key := buildObjectKey(prefix, r.URL.Query().Get("path"), shared)
	if key == "" {
		http.Error(w, "path is required: pass ?path=<object path>", http.StatusBadRequest)
		return
	}
	switch err := h.Store.Delete(r.Context(), key); {
	case errors.Is(err, ErrNotFound):
		http.Error(w, "not found", http.StatusNotFound)
	case err != nil:
		slog.ErrorContext(r.Context(), "dump delete: failed", "key", key, "err", err)
		http.Error(w, "failed to delete object", http.StatusInternalServerError)
	default:
		slog.InfoContext(r.Context(), "dump deleted", "key", key)
		w.WriteHeader(http.StatusNoContent)
		h.Notes.noteDelete(r, r.URL.Query().Get("path"))
	}
}

// callerPrefix resolves the authenticated caller's prefix, scoping shared vessels to
// <owner>/shared/<vessel>, and writes the error response when resolution fails.
func (h *DumpHandler) callerPrefix(w http.ResponseWriter, r *http.Request) (prefix string, shared, ok bool) {
	caller, ok := moduleapi.ViewerFromContext(r.Context())
	if !ok || caller.Vessel == "" {
		http.Error(w, "unauthenticated", http.StatusUnauthorized)
		return "", false, false
	}
	if h.Handle == nil {
		http.Error(w, "the dump cannot resolve its owners", http.StatusServiceUnavailable)
		return "", false, false
	}
	owner, err := h.Handle(r.Context(), caller.VesselOwnerID)
	switch {
	case errors.Is(err, errNoHandle):
		http.Error(w, "calling vessel has no owner; cannot resolve a dump prefix", http.StatusBadRequest)
		return "", false, false
	case err != nil:
		slog.ErrorContext(r.Context(), "dump: owner handle lookup failed", "vessel", caller.Vessel, "err", err)
		http.Error(w, "failed to resolve the dump prefix", http.StatusInternalServerError)
		return "", false, false
	}
	if caller.SharedPolicy.Shared() {
		if strings.ContainsAny(caller.Vessel, "/\\") || caller.Vessel == "." || caller.Vessel == ".." {
			http.Error(w, "invalid vessel name", http.StatusBadRequest)
			return "", false, false
		}
		return owner + "/shared/" + caller.Vessel, true, true
	}
	return owner, false, true
}

func buildObjectKey(prefix, userPath string, shared bool) string {
	if !shared {
		return ObjectKey(prefix, userPath)
	}
	rel := cleanRelPath(userPath)
	if rel == "" {
		return ""
	}
	owner, sub, ok := strings.Cut(prefix, "/")
	base := ObjectKey(owner, sub)
	if !ok || base == "" {
		return ""
	}
	return base + "/" + rel
}

func (h *DumpHandler) resolveUploadLimit(publish bool) int64 {
	if h.maxUploadBytes > 0 {
		return h.maxUploadBytes
	}
	if publish {
		return max(int64(maxStagedBytes), int64(dumpapi.MaxStagedFile)) + maxMultipartOverhead
	}
	return defaultMaxUploadBytes
}

// HandleUpload implements POST /agent/dump.
func (h *DumpHandler) HandleUpload(w http.ResponseWriter, r *http.Request) {
	prefix, shared, ok := h.callerPrefix(w, r)
	if !ok {
		return
	}
	caller, _ := moduleapi.ViewerFromContext(r.Context())

	public := isTrue(r.URL.Query().Get("public"))
	publish := isTrue(r.URL.Query().Get("publish"))
	if shared && (public || publish) && !caller.SharedPolicy.Allowed(sharedPublic) {
		http.Error(w,
			"shared vessels may not upload public or staged objects unless dump-public is enabled",
			http.StatusForbidden)
		return
	}
	if publish && (public || h.Publisher == nil) {
		http.Error(w, "publish=true needs a gateway with public image links, and never public=true", http.StatusBadRequest)
		return
	}

	r.Body = http.MaxBytesReader(w, r.Body, h.resolveUploadLimit(publish))
	body, userPath, contentType, cleanup, err := h.readUpload(r)
	if err != nil {
		if isUploadTooLarge(err) {
			http.Error(w, "upload exceeds maximum allowed size", http.StatusRequestEntityTooLarge)
			return
		}
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	defer cleanup()

	if strings.ContainsFunc(userPath, func(r rune) bool { return r < 0x20 || r == 0x7f }) {
		http.Error(w, "path must not contain control characters", http.StatusBadRequest)
		return
	}
	if publish {
		h.stage(w, r, caller.Vessel, prefix, userPath, shared, contentType, body)
		return
	}
	key := buildObjectKey(prefix, userPath, shared)
	if key == "" {
		http.Error(w, "path is required: pass ?path=<object path> (or a multipart 'path' field)",
			http.StatusBadRequest)
		return
	}
	if contentType == "" {
		contentType = contentTypeForPath(key)
	}

	blob, err := h.Store.Put(r.Context(), key, body, PutOptions{
		ContentType: contentType,
		Public:      public,
	})
	if err != nil {
		if isUploadTooLarge(err) {
			http.Error(w, "upload exceeds maximum allowed size", http.StatusRequestEntityTooLarge)
			return
		}
		slog.ErrorContext(r.Context(), "dump upload: put failed", "key", key, "vessel", caller.Vessel, "err", err)
		http.Error(w, "failed to store object", http.StatusInternalServerError)
		return
	}
	slog.InfoContext(r.Context(), "dump uploaded",
		"key", key, "vessel", caller.Vessel, "public", public, "bytes", blob.Size)

	resp := DumpResponse{
		URL:         h.servingURL(key),
		ObjectPath:  key,
		Public:      public,
		Size:        blob.Size,
		ContentType: blob.ContentType,
	}
	moduleapi.WriteJSONStatus(w, http.StatusCreated, resp)
	h.Notes.noteUpload(r, caller.Vessel, resp)
}

// stage stores a PNG, JPEG or GIF of at most 50 MB and 25 MP, or any other file of at most
// dumpapi.MaxStagedFile, under the owner's staged prefix.
func (h *DumpHandler) stage(w http.ResponseWriter, r *http.Request, vessel, prefix, userPath string,
	shared bool, contentType string, body io.Reader) {
	key := stagedKeyFor(prefix, userPath, shared)
	if key == "" {
		http.Error(w, "path is required, without ? # or %, and short enough for an image link", http.StatusBadRequest)
		return
	}
	br := bufio.NewReader(body)
	head, _ := br.Peek(8)
	ct, limit := imageType(head), int64(maxStagedBytes)
	var in io.Reader = br
	if ct != "" {
		var cfgHead bytes.Buffer
		cfg, format, err := image.DecodeConfig(io.TeeReader(br, &cfgHead))
		if err != nil || ct != "image/"+format {
			http.Error(w, "publish=true could not read this "+ct+" image", http.StatusBadRequest)
			return
		}
		if cfg.Width <= 0 || cfg.Height <= 0 || int64(cfg.Width)*int64(cfg.Height) > maxStagedPixels {
			http.Error(w, "publish=true takes images of at most 25 megapixels", http.StatusBadRequest)
			return
		}
		in = io.MultiReader(&cfgHead, br)
	} else {
		ct, limit = contentType, dumpapi.MaxStagedFile
		if ct == "" {
			ct = contentTypeForPath(key)
		}
	}
	blob, err := putCapped(r.Context(), h.Store, key, ct, in, limit)
	switch {
	case isUploadTooLarge(err):
		http.Error(w, fmt.Sprintf("a staged %s is at most %s", stagedKind(ct), humanBytes(limit)),
			http.StatusRequestEntityTooLarge)
		return
	case err != nil:
		slog.ErrorContext(r.Context(), "dump stage: put failed", "key", key, "vessel", vessel, "err", err)
		http.Error(w, "failed to store object", http.StatusInternalServerError)
		return
	}
	slog.InfoContext(r.Context(), "dump staged", "key", key, "vessel", vessel, "bytes", blob.Size,
		"generation", blob.Generation)
	resp := DumpResponse{
		URL:         h.servingURL(key),
		ObjectPath:  key,
		Size:        blob.Size,
		ContentType: ct,
		PublishRef:  h.Publisher.Ref(key, blob.Generation),
	}
	moduleapi.WriteJSONStatus(w, http.StatusCreated, resp)
	h.Notes.noteUpload(r, vessel, resp)
}

func stagedKind(ct string) string {
	if strings.HasPrefix(ct, "image/") {
		return "image"
	}
	return "file"
}

var errTooLarge = errors.New("dump: staged object over its size limit")

// putCapped stores r at key, failing with errTooLarge past limit bytes.
func putCapped(ctx context.Context, store Store, key, ct string, r io.Reader, limit int64) (Blob, error) {
	lr := &io.LimitedReader{R: r, N: limit + 1}
	return store.Put(ctx, key, capped{lr, lr}, PutOptions{ContentType: ct})
}

// capped fails a read once lr has given more than its limit less one.
type capped struct {
	lr *io.LimitedReader
	r  io.Reader
}

func (c capped) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	if c.lr.N <= 0 {
		return n, errTooLarge
	}
	return n, err
}

func isUploadTooLarge(err error) bool {
	var maxErr *http.MaxBytesError
	return errors.Is(err, errTooLarge) || errors.As(err, &maxErr)
}

// readUpload extracts the object bytes, target path, and content type from either a
// multipart/form-data upload or a raw body; cleanup releases any multipart temp files.
func (h *DumpHandler) readUpload(r *http.Request) (
	body io.Reader, userPath, contentType string, cleanup func(), err error,
) {
	cleanup = func() {}
	userPath = r.URL.Query().Get("path")

	ct := r.Header.Get("Content-Type")
	if mt, _, _ := mime.ParseMediaType(ct); mt == "multipart/form-data" {
		if perr := r.ParseMultipartForm(32 << 20); perr != nil {
			if isUploadTooLarge(perr) {
				return nil, "", "", cleanup, perr
			}
			return nil, "", "", cleanup, errors.New("invalid multipart form")
		}
		file, header, ferr := r.FormFile("file")
		if ferr != nil {
			if r.MultipartForm != nil {
				_ = r.MultipartForm.RemoveAll()
			}
			return nil, "", "", cleanup, errors.New("multipart upload requires a 'file' part")
		}
		if userPath == "" {
			userPath = r.FormValue("path")
		}
		if userPath == "" {
			userPath = header.Filename
		}
		return file, userPath, header.Header.Get("Content-Type"), func() {
			_ = file.Close()
			if r.MultipartForm != nil {
				_ = r.MultipartForm.RemoveAll()
			}
		}, nil
	}

	if ct != "" && ct != "application/x-www-form-urlencoded" {
		contentType = ct
	}
	return r.Body, userPath, contentType, cleanup, nil
}

// servingURL builds the stable URL for an object key. Subdomain-style when a
// PublicBaseURL is configured, else path-style on the gateway.
func (h *DumpHandler) servingURL(key string) string {
	if base := strings.TrimRight(h.PublicBaseURL, "/"); base != "" {
		return base + "/" + key
	}
	if gw := strings.TrimRight(h.GatewayURL, "/"); gw != "" {
		return gw + "/dump/" + key
	}
	return "/dump/" + key
}

func contentTypeForPath(p string) string {
	if ct := mime.TypeByExtension(path.Ext(p)); ct != "" {
		return ct
	}
	return "application/octet-stream"
}

func isTrue(v string) bool {
	b, _ := strconv.ParseBool(strings.TrimSpace(v))
	return b
}

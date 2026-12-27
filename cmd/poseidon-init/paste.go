package main

import (
	"crypto/rand"
	"encoding/hex"
	"io"
	"net/http"
	"os"
	"path/filepath"
)

const (
	pastePath     = "/__poseidon/paste"
	pasteHeader   = "X-Poseidon-Paste"
	maxPasteBytes = 20 << 20
)

var pasteExt = map[string]string{
	"image/png":  ".png",
	"image/jpeg": ".jpg",
	"image/gif":  ".gif",
	"image/webp": ".webp",
}

// servePaste stores an image the terminal page took off the browser clipboard and answers with its
// in-pod path. The custom header forces a CORS preflight nothing answers, so another site can't post.
func (p *auditProxy) servePaste(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if r.Header.Get(pasteHeader) != "1" {
		http.Error(w, "missing "+pasteHeader, http.StatusForbidden)
		return
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxPasteBytes))
	if err != nil {
		http.Error(w, "image too large", http.StatusRequestEntityTooLarge)
		return
	}
	ext, ok := pasteExt[http.DetectContentType(body)]
	if !ok {
		http.Error(w, "not a png, jpeg, gif or webp image", http.StatusUnsupportedMediaType)
		return
	}
	if err := os.MkdirAll(p.pasteDir, 0o700); err != nil {
		http.Error(w, "cannot store image", http.StatusInternalServerError)
		return
	}
	var id [8]byte
	_, _ = rand.Read(id[:])
	path := filepath.Join(p.pasteDir, "paste-"+hex.EncodeToString(id[:])+ext)
	if err := os.WriteFile(path, body, 0o600); err != nil {
		http.Error(w, "cannot store image", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	_, _ = io.WriteString(w, path)
}

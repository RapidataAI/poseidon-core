package dump

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"mime"
	"net/http"
	"path"
	"strconv"
	"strings"
	"time"
)

// grantSegment opens a grant path, "{mount}_grant/{token}/{key}"; an owner segment is an email,
// so no object key starts with it.
const grantSegment = "_grant"

// grantTTL is how long a page left open in a tab can still load its own files.
const grantTTL = 2 * time.Hour

func (s *Server) clock() time.Time {
	if s.now != nil {
		return s.now()
	}
	return time.Now()
}

// mintGrant returns a token that reads scope, or every key under it, until grantTTL from now.
func (s *Server) mintGrant(scope string) string {
	exp := s.clock().Add(grantTTL).Unix()
	return strconv.FormatInt(exp, 36) + "." + s.grantMAC(scope, exp)
}

// grantAllows reports whether token is unexpired and was minted for a directory below its owner holding key.
func (s *Server) grantAllows(token, key string) bool {
	expPart, mac, ok := strings.Cut(token, ".")
	if !ok || len(s.GrantKey) == 0 || key == "" || strings.HasPrefix(key, "/") || path.Clean(key) != key {
		return false
	}
	exp, err := strconv.ParseInt(expPart, 36, 64)
	if err != nil || s.clock().Unix() >= exp {
		return false
	}
	for dir := path.Dir(key); dir != "/" && strings.Contains(dir, "/"); dir = path.Dir(dir) {
		if hmac.Equal([]byte(mac), []byte(s.grantMAC(dir, exp))) {
			return true
		}
	}
	return false
}

func (s *Server) grantMAC(dir string, exp int64) string {
	m := hmac.New(sha256.New, s.GrantKey)
	m.Write([]byte(dir + "\x00" + strconv.FormatInt(exp, 10)))
	return base64.RawURLEncoding.EncodeToString(m.Sum(nil))
}

// splitGrant takes a grant off the front of rest, the request path below the mount.
func splitGrant(rest string) (token, after string) {
	tail, ok := strings.CutPrefix(strings.TrimPrefix(rest, "/"), grantSegment+"/")
	if !ok {
		return "", rest
	}
	token, after, _ = strings.Cut(tail, "/")
	return token, after
}

// subresource is a non-navigation subresource request a page makes; document and embed
// destinations must still sign in even with a grant URL.
func subresource(r *http.Request) bool {
	if r.Header.Get("Sec-Fetch-Mode") == "navigate" {
		return false
	}
	switch r.Header.Get("Sec-Fetch-Dest") {
	case "", "document", "iframe", "frame", "fencedframe", "object", "embed":
		return false
	default:
		return true
	}
}

func isHTMLContentType(ct string) bool {
	mt, _, _ := mime.ParseMediaType(ct)
	return mt == "text/html" || mt == "application/xhtml+xml"
}

// needsGrant is a signed-in browser opening a private page in a tab or a same-origin frame; its own
// files load only through a grant in its URL, as the sandbox keeps the cookie off every request the page makes.
func (s *Server) needsGrant(r *http.Request, attrs Blob) bool {
	dest := r.Header.Get("Sec-Fetch-Dest")
	framed := dest == "iframe" && r.Header.Get("Sec-Fetch-Site") == "same-origin"
	if len(s.GrantKey) == 0 || attrs.Public || (dest != "document" && !framed) {
		return false
	}
	return isHTMLContentType(attrs.ContentType)
}

// redirectToGrant sends the page to its own URL under a fresh grant for its directory, so the
// relative URLs inside it resolve under the grant too.
func (s *Server) redirectToGrant(w http.ResponseWriter, r *http.Request, mount, key string) {
	_, rest := splitGrant(strings.TrimPrefix(r.URL.EscapedPath(), mount))
	target := mount + grantSegment + "/" + s.mintGrant(path.Dir(key)) + "/" + strings.TrimPrefix(rest, "/")
	if q := r.URL.RawQuery; q != "" {
		target += "?" + q
	}
	w.Header().Set("Cache-Control", "no-store")
	http.Redirect(w, r, target, http.StatusFound)
}

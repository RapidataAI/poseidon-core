package dump

import (
	"errors"
	"fmt"
	"io"
	"log/slog"
	"mime"
	"net/http"
	"net/url"
	"path"
	"strconv"
	"strings"
	"time"
)

// sandboxCSP is the Content-Security-Policy every served object carries. The
// bare `sandbox` keyword would also block scripts and forms; the allow-* tokens
// keep a hosted page usable. `allow-same-origin` is deliberately absent — that
// is the token that would hand the page the gateway's origin (and with it the
// viewer's session).
const sandboxCSP = "sandbox allow-scripts allow-forms allow-popups allow-modals allow-downloads"

// Server serves dump objects over HTTP. It is the read side of the file dump:
// a stable, always-on surface fronted by the gateway (no vessel need be awake).
//
// Gating: an object is login-gated by default — an unauthenticated browser is
// bounced to OIDC login, and any signed-in user can read any dump URL, whoever
// uploaded it. Ownership scopes only *writing*: a vessel can only upload into, and delete
// from, its own prefix (see agentapi.DumpHandler). Only an object explicitly
// marked public at upload time is served without any check at all
// (public-access-prevention on the bucket forbids a truly public object, so the
// gateway dropping its gate IS the public link). Public is never the default.
type Server struct {
	Store Store
	// AuthedHandle reports whether r carries a recognized credential — a browser
	// session cookie, or an agent pod's vessel bearer — returning the caller's
	// handle, which only a staged image checks; any authenticated caller may read
	// any other object. Nil disables gating (local dev with OIDC off), serving
	// every object openly — production always wires this.
	AuthedHandle func(r *http.Request) (handle string, ok bool)
	// GrantKey signs the read grants that let a private page load its own files from inside
	// the sandbox; nil mints none, so such a page loads only what it inlines or what is public.
	GrantKey []byte
	now      func() time.Time
}

// serve answers rest, the request path below mount.
func (s *Server) serve(w http.ResponseWriter, r *http.Request, mount, rest string) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	token, rest := splitGrant(rest)
	key := normalizeServeKey(rest)
	if key == "" {
		http.Error(w, "not found", http.StatusNotFound)
		return
	}
	if strings.HasPrefix(key, stagedPrefix) {
		s.serveStaged(w, r, key, stagedOwner(key))
		return
	}
	granted := token != "" && subresource(r) && s.grantAllows(token, key)

	attrs, err := s.Store.Attrs(r.Context(), key)
	switch {
	case errors.Is(err, ErrNotFound):
		s.serveMissing(w, r, key, granted)
	case err != nil:
		slog.ErrorContext(r.Context(), "dump serve: attrs failed", "key", key, "err", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
	case granted && !isHTMLContentType(attrs.ContentType):
		s.stream(w, r, attrs, true)
	case s.authorize(w, r, attrs.Public):
		if s.needsGrant(r, attrs) && strings.Contains(path.Dir(key), "/") && !s.grantAllows(token, key) {
			s.redirectToGrant(w, r, mount, key)
			return
		}
		s.stream(w, r, attrs, attrs.Public)
	}
}

// serveStaged shows a staged image to its owner alone, signed in or through their own vessel;
// to anyone else it is as missing as a key nobody wrote.
func (s *Server) serveStaged(w http.ResponseWriter, r *http.Request, key, owner string) {
	if s.AuthedHandle != nil {
		handle, ok := s.AuthedHandle(r)
		if !ok {
			redirectToLogin(w, r)
			return
		}
		if owner == "" || OwnerPrefix(handle) != owner {
			http.Error(w, "not found", http.StatusNotFound)
			return
		}
	}
	attrs, err := s.Store.Attrs(r.Context(), key)
	switch {
	case errors.Is(err, ErrNotFound):
		http.Error(w, "not found", http.StatusNotFound)
	case err != nil:
		slog.ErrorContext(r.Context(), "dump serve: attrs failed", "key", key, "err", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
	default:
		w.Header().Set("Cache-Control", "private, no-store")
		s.stream(w, r, attrs, false)
	}
}

// serveMissing answers a key with no object behind it. A directory URL that
// lost its trailing slash ("…/site" for "…/site/index.html") is redirected
// rather than 404'd, because that is the shape of a pasted share link.
// Otherwise the answer is deliberately the same one an *existing* login-gated
// object gives an anonymous caller, so the surface can't be used to enumerate
// keys without signing in first.
func (s *Server) serveMissing(w http.ResponseWriter, r *http.Request, key string, granted bool) {
	if idx, err := s.Store.Attrs(r.Context(), key+"/index.html"); err == nil {
		if !granted && !s.authorize(w, r, idx.Public) {
			return
		}
		target := r.URL.Path + "/"
		if q := r.URL.RawQuery; q != "" {
			target += "?" + q
		}
		http.Redirect(w, r, target, http.StatusMovedPermanently)
		return
	}
	if !granted && !s.authorize(w, r, false) {
		return
	}
	http.Error(w, "not found", http.StatusNotFound)
}

// authorize applies the public/SSO gate. It reports whether the caller may see
// the object; when it may not, the login redirect has already been written.
func (s *Server) authorize(w http.ResponseWriter, r *http.Request, public bool) bool {
	if public || s.AuthedHandle == nil {
		return true
	}
	if _, ok := s.AuthedHandle(r); !ok {
		redirectToLogin(w, r)
		return false
	}
	return true
}

// stream writes the object's headers and (for GET) its bytes; cors marks bytes any page may read
// without the viewer's cookie, a grant's files or a public object.
func (s *Server) stream(w http.ResponseWriter, r *http.Request, attrs Blob, cors bool) {
	offset, length, partial := int64(0), int64(-1), false
	if h := r.Header.Get("Range"); h != "" {
		var ok bool
		if offset, length, ok = parseRange(h, attrs.Size); !ok {
			w.Header().Set("Content-Range", "bytes */"+strconv.FormatInt(attrs.Size, 10))
			http.Error(w, "range not satisfiable", http.StatusRequestedRangeNotSatisfiable)
			return
		}
		partial = length >= 0
	}
	rc, body, err := s.Store.Open(r.Context(), attrs.Key, offset, length)
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			http.Error(w, "not found", http.StatusNotFound)
			return
		}
		slog.ErrorContext(r.Context(), "dump serve: open failed", "key", attrs.Key, "err", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	defer rc.Close()

	if body.ContentType != "" {
		w.Header().Set("Content-Type", body.ContentType)
	}
	w.Header().Set("Accept-Ranges", "bytes")
	if partial {
		w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", offset, offset+length-1, attrs.Size))
		w.Header().Set("Content-Length", strconv.FormatInt(length, 10))
	} else if body.Size > 0 {
		w.Header().Set("Content-Length", strconv.FormatInt(body.Size, 10))
	}
	if r.URL.Query().Get("download") == "1" {
		disp := mime.FormatMediaType("attachment", map[string]string{"filename": path.Base(attrs.Key)})
		w.Header().Set("Content-Disposition", disp)
	}
	if body.CacheControl != "" {
		w.Header().Set("Cache-Control", body.CacheControl)
	}
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Referrer-Policy", "no-referrer")
	// Dump objects run on the gateway's domain, so the sandbox puts them in an opaque origin.
	w.Header().Set("Content-Security-Policy", sandboxCSP)
	if cors && !isHTMLContentType(body.ContentType) {
		// A sandboxed page's origin is opaque, so CORS subresources need ACAO: *.
		w.Header().Set("Access-Control-Allow-Origin", "*")
	}
	if partial {
		w.WriteHeader(http.StatusPartialContent)
	} else {
		w.WriteHeader(http.StatusOK)
	}
	if r.Method == http.MethodHead {
		return
	}
	if _, err := io.Copy(w, rc); err != nil {
		slog.WarnContext(r.Context(), "dump serve: copy interrupted", "key", attrs.Key, "err", err)
	}
}

// parseRange resolves a single-range "bytes=" header against size into an offset and length;
// length -1 means the whole object (a malformed or multi-range header), and !ok is a 416.
func parseRange(h string, size int64) (offset, length int64, ok bool) {
	spec, found := strings.CutPrefix(h, "bytes=")
	first, last, dash := strings.Cut(strings.TrimSpace(spec), "-")
	if !found || !dash || strings.Contains(spec, ",") {
		return 0, -1, true
	}
	if first == "" {
		n, err := strconv.ParseInt(last, 10, 64)
		if err != nil || n < 0 {
			return 0, -1, true
		}
		if n == 0 || size == 0 {
			return 0, 0, false
		}
		n = min(n, size)
		return size - n, n, true
	}
	start, err := strconv.ParseInt(first, 10, 64)
	if err != nil || start < 0 {
		return 0, -1, true
	}
	end := size - 1
	if last != "" {
		e, err := strconv.ParseInt(last, 10, 64)
		if err != nil || e < start {
			return 0, -1, true
		}
		end = min(e, size-1)
	}
	if start >= size {
		return 0, 0, false
	}
	return start, end - start + 1, true
}

// StripPrefixHandler returns an http.Handler that serves objects under a URL
// path prefix (e.g. "/dump/"), used for the path-based mount on the gateway's
// main domain. The object key is the request path with the prefix removed.
func (s *Server) StripPrefixHandler(prefix string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.serve(w, r, prefix, strings.TrimPrefix(r.URL.Path, prefix))
	})
}

// HostHandler serves the dump's own host: the whole request path is the object key.
func (s *Server) HostHandler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { s.serve(w, r, "/", r.URL.Path) })
}

// normalizeServeKey turns a request path into an object key: strips the leading
// slash and, for a directory-style request ("…/"), appends index.html so a
// static site's root renders.
func normalizeServeKey(key string) string {
	key = strings.TrimPrefix(key, "/")
	if key == "" || strings.HasSuffix(key, "/") {
		key += "index.html"
	}
	return key
}

// redirectToLogin bounces an unauthenticated request to the OIDC login,
// carrying an ABSOLUTE return URL so that after login (whose callback lands on
// the gateway's main domain) the browser comes back to this exact object on the
// dump host. A relative rd would resolve against the callback's host and miss
// the dump subdomain.
func redirectToLogin(w http.ResponseWriter, r *http.Request) {
	back := absoluteURL(r)
	http.Redirect(w, r, "/auth/login?rd="+url.QueryEscape(back), http.StatusFound)
}

func absoluteURL(r *http.Request) string {
	// Behind the ingress the gateway sees plain HTTP; the public scheme is
	// carried by X-Forwarded-Proto. Default to https (the only scheme the dump
	// is exposed on) so the return URL is correct even without the header.
	scheme := "https"
	if proto := r.Header.Get("X-Forwarded-Proto"); proto != "" {
		scheme = proto
	}
	return scheme + "://" + r.Host + r.URL.RequestURI()
}

package dump

import (
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
)

func seedStore() *fakeStore {
	s := newFakeStore()
	s.seed("riley@example.com/index.html", "<h1>public</h1>", "text/html", true)
	s.seed("riley@example.com/private.txt", "secret", "text/plain", false)
	s.seed("riley@example.com/site/index.html", "<h1>site</h1>", "text/html", true)
	return s
}

// unauth is an AuthedHandle func standing in for "no valid session".
func unauth(*http.Request) (string, bool) { return "", false }

// authAs returns an AuthedHandle func standing in for a logged-in user.
func authAs(email string) func(*http.Request) (string, bool) {
	return func(*http.Request) (string, bool) { return email, true }
}

// A public object serves to anyone with its stored type; a directory serves its index; HEAD
// answers without a body; a missing key is a 404.
func TestServe(t *testing.T) {
	srv := &Server{Store: seedStore(), AuthedHandle: unauth}
	for _, tc := range []struct {
		method, key string
		want        int
		body, ctype string
	}{
		{http.MethodGet, "/riley@example.com/index.html", http.StatusOK, "<h1>public</h1>", "text/html"},
		{http.MethodGet, "/riley@example.com/site/", http.StatusOK, "<h1>site</h1>", "text/html"},
		{http.MethodHead, "/riley@example.com/index.html", http.StatusOK, "", "text/html"},
		{http.MethodGet, "/riley@example.com/missing", http.StatusFound, "", ""},
	} {
		w := httptest.NewRecorder()
		srv.ServeKey(w, httptest.NewRequest(tc.method, tc.key, nil), tc.key)
		if w.Code != tc.want || (tc.want == http.StatusOK && (w.Body.String() != tc.body ||
			w.Header().Get("Content-Type") != tc.ctype || w.Header().Get("X-Content-Type-Options") != "nosniff")) {
			t.Errorf("%s %s = %d %q %v", tc.method, tc.key, w.Code, w.Body, w.Header())
		}
	}
	srv.AuthedHandle = authAs("riley@example.com")
	w := httptest.NewRecorder()
	srv.ServeKey(w, httptest.NewRequest(http.MethodGet, "/riley@example.com/missing", nil), "/riley@example.com/missing")
	if w.Code != http.StatusNotFound {
		t.Errorf("signed-in missing = %d, want 404", w.Code)
	}
}

func TestServe_SandboxesUploadedContent(t *testing.T) {
	srv := &Server{Store: seedStore(), AuthedHandle: authAs("riley@example.com")}
	for _, key := range []string{"/riley@example.com/index.html", "/riley@example.com/private.txt"} {
		r := httptest.NewRequest(http.MethodGet, key, nil)
		w := httptest.NewRecorder()
		srv.ServeKey(w, r, key)

		csp := w.Header().Get("Content-Security-Policy")
		if !strings.HasPrefix(csp, "sandbox") {
			t.Fatalf("%s: csp = %q, want a sandbox policy", key, csp)
		}
		// allow-same-origin would defeat the point: it hands an uploaded page the
		// gateway's origin, and with it the viewer's dashboard session.
		if strings.Contains(csp, "allow-same-origin") {
			t.Fatalf("%s: csp allows same-origin: %q", key, csp)
		}
	}
}

func TestServe_DirectoryWithoutTrailingSlashRedirects(t *testing.T) {
	srv := &Server{Store: seedStore(), AuthedHandle: unauth}
	h := srv.StripPrefixHandler("/dump/")
	r := httptest.NewRequest(http.MethodGet, "/dump/riley@example.com/site", nil)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)

	if w.Code != http.StatusMovedPermanently {
		t.Fatalf("status = %d, want 301", w.Code)
	}
	if got := w.Header().Get("Location"); got != "/dump/riley@example.com/site/" {
		t.Fatalf("location = %q", got)
	}
}

func TestServe_DirectoryRedirectRespectsGate(t *testing.T) {
	store := seedStore()
	store.seed("mads@example.com/private-site/index.html", "<h1>theirs</h1>", "text/html", false)
	// Redirecting would confirm the directory exists, so the gate has to run
	// before the redirect — an anonymous caller is sent to login, not to "/".
	srv := &Server{Store: store, AuthedHandle: unauth}
	r := httptest.NewRequest(http.MethodGet, "/mads@example.com/private-site", nil)
	w := httptest.NewRecorder()
	srv.ServeKey(w, r, "/mads@example.com/private-site")

	if w.Code != http.StatusFound {
		t.Fatalf("status = %d, want 302 login redirect", w.Code)
	}

	// A signed-in teammate follows the redirect into someone else's static site.
	srv.AuthedHandle = authAs("riley@example.com")
	w = httptest.NewRecorder()
	srv.ServeKey(w, httptest.NewRequest(http.MethodGet, "/mads@example.com/private-site", nil), "/mads@example.com/private-site")
	if w.Code != http.StatusMovedPermanently {
		t.Fatalf("status = %d, want 301", w.Code)
	}
}

// On the dump's own host the whole path is the key, behind the same gate.
func TestServe_HostHandler(t *testing.T) {
	h := (&Server{Store: seedStore(), AuthedHandle: unauth}).HostHandler()
	for path, want := range map[string]int{"/riley@example.com/index.html": http.StatusOK, "/riley@example.com/private.txt": http.StatusFound} {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "https://dump.example.com"+path, nil))
		if w.Code != want {
			t.Errorf("%s = %d, want %d", path, w.Code, want)
		}
	}
}

// ServeKey serves the object at key ("{email}/{path}", optionally behind a grant) as the dump
// host does, applying the public/SSO gate.
func (s *Server) ServeKey(w http.ResponseWriter, r *http.Request, key string) {
	s.serve(w, r, "/", key)
}

func TestServe_RangeAndDownload(t *testing.T) {
	store := seedStore()
	store.seed("riley@example.com/clips/video.mp4", "0123456789", "video/mp4", true)
	srv := &Server{Store: store}
	for _, tc := range []struct {
		name, query, rng         string
		code                     int
		body, contentRange, disp string
	}{
		{name: "no range", code: http.StatusOK, body: "0123456789"},
		{name: "closed range", rng: "bytes=0-3", code: http.StatusPartialContent, body: "0123", contentRange: "bytes 0-3/10"},
		{name: "open range", rng: "bytes=7-", code: http.StatusPartialContent, body: "789", contentRange: "bytes 7-9/10"},
		{name: "suffix range", rng: "bytes=-2", code: http.StatusPartialContent, body: "89", contentRange: "bytes 8-9/10"},
		{name: "end past size clamps", rng: "bytes=5-99", code: http.StatusPartialContent, body: "56789", contentRange: "bytes 5-9/10"},
		{name: "start past size", rng: "bytes=10-", code: http.StatusRequestedRangeNotSatisfiable, contentRange: "bytes */10"},
		{name: "multi range serves whole", rng: "bytes=0-1,4-5", code: http.StatusOK, body: "0123456789"},
		{name: "download", query: "?download=1", code: http.StatusOK, body: "0123456789", disp: `attachment; filename=video.mp4`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := httptest.NewRequest(http.MethodGet, "/dump/riley@example.com/clips/video.mp4"+tc.query, nil)
			if tc.rng != "" {
				r.Header.Set("Range", tc.rng)
			}
			w := httptest.NewRecorder()
			srv.StripPrefixHandler("/dump/").ServeHTTP(w, r)
			if w.Code != tc.code {
				t.Fatalf("status = %d, want %d", w.Code, tc.code)
			}
			if tc.code != http.StatusRequestedRangeNotSatisfiable {
				if w.Body.String() != tc.body || w.Header().Get("Content-Length") != strconv.Itoa(len(tc.body)) {
					t.Fatalf("body = %q (Content-Length %s), want %q", w.Body.String(), w.Header().Get("Content-Length"), tc.body)
				}
				if w.Header().Get("Accept-Ranges") != "bytes" {
					t.Fatalf("Accept-Ranges = %q", w.Header().Get("Accept-Ranges"))
				}
			}
			if got := w.Header().Get("Content-Range"); got != tc.contentRange {
				t.Fatalf("Content-Range = %q, want %q", got, tc.contentRange)
			}
			if got := w.Header().Get("Content-Disposition"); got != tc.disp {
				t.Fatalf("Content-Disposition = %q, want %q", got, tc.disp)
			}
		})
	}
}

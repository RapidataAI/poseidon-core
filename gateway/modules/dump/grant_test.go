package dump

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func grantStore() *fakeStore {
	s := seedStore()
	s.seed("riley@example.com/site/app.js", "console.log(1)", "application/javascript", true)
	s.seed("riley@example.com/deck/index.html", "<img src=img/a.png>", "text/html; charset=utf-8", false)
	s.seed("riley@example.com/deck/page.xhtml", "<html/>", "application/xhtml+xml", false)
	s.seed("riley@example.com/deck/img/a.png", "png", "image/png", false)
	s.seed("riley@example.com/other/b.png", "other", "image/png", false)
	s.seed("riley@example.com/report.html", "<p>report", "text/html", false)
	s.seed("mads@example.com/deck/img/a.png", "theirs", "image/png", false)
	return s
}

// grantServer signs in exactly the requests carrying the "session" cookie, as the browser
// sends it on a navigation but not on anything a sandboxed page loads.
func grantServer(store *fakeStore) *Server {
	return &Server{Store: store, GrantKey: []byte("test grant key"), AuthedHandle: func(r *http.Request) (string, bool) {
		_, err := r.Cookie("session")
		return "riley@example.com", err == nil
	}}
}

func fetch(h http.Handler, target, dest string, signedIn bool) *httptest.ResponseRecorder {
	return fetchWithMeta(h, target, dest, "", "", signedIn)
}

func fetchWithMeta(h http.Handler, target, dest, mode, site string, signedIn bool) *httptest.ResponseRecorder {
	r := httptest.NewRequest(http.MethodGet, target, nil)
	r.Header.Set("Sec-Fetch-Dest", dest)
	r.Header.Set("Sec-Fetch-Mode", mode)
	r.Header.Set("Sec-Fetch-Site", site)
	if signedIn {
		r.AddCookie(&http.Cookie{Name: "session", Value: "c1"})
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

// A signed-in browser opening a private page, in a tab or in a frame on a dashboard page, lands on
// it under a grant, and the files beside and below it then load through that grant without the cookie.
func TestGrant_PageLoadsItsOwnFiles(t *testing.T) {
	h := grantServer(grantStore()).StripPrefixHandler("/dump/")
	for _, tc := range []struct{ name, dest, site string }{
		{"tab", "document", "none"},
		{"same-origin frame", "iframe", "same-origin"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if w := fetchWithMeta(h, "/dump/riley@example.com/deck/", tc.dest, "navigate", tc.site, false); !strings.HasPrefix(w.Header().Get("Location"), "/auth/login") {
				t.Fatalf("signed-out navigation = %d %q, want the login bounce", w.Code, w.Header().Get("Location"))
			}
			w := fetchWithMeta(h, "/dump/riley@example.com/deck/", tc.dest, "navigate", tc.site, true)
			loc := w.Header().Get("Location")
			if w.Code != http.StatusFound || !strings.HasPrefix(loc, "/dump/_grant/") || !strings.HasSuffix(loc, "/riley@example.com/deck/") ||
				w.Header().Get("Cache-Control") != "no-store" {
				t.Fatalf("navigation = %d %q %v", w.Code, loc, w.Header())
			}
			if w := fetchWithMeta(h, loc, tc.dest, "navigate", tc.site, true); w.Code != http.StatusOK || w.Body.String() != "<img src=img/a.png>" {
				t.Fatalf("page under its grant = %d %q %q", w.Code, w.Header().Get("Location"), w.Body)
			}
			w = fetch(h, strings.TrimSuffix(loc, "/")+"/img/a.png", "image", false)
			if w.Code != http.StatusOK || w.Body.String() != "png" || w.Header().Get("Content-Security-Policy") != sandboxCSP {
				t.Fatalf("image under the grant = %d %q %v", w.Code, w.Body, w.Header())
			}
			if w := fetch(h, strings.TrimSuffix(loc, "/")+"/img/missing.png", "image", false); w.Code != http.StatusNotFound {
				t.Fatalf("missing file under the grant = %d, want 404", w.Code)
			}
		})
	}
}

// Non-HTML subresources under a grant or public object carry CORS; HTML documents and
// cookie-authorized reads never do, and every response sets Referrer-Policy: no-referrer.
func TestServe_CORS(t *testing.T) {
	srv := grantServer(grantStore())
	token := srv.mintGrant("riley@example.com/deck")
	h := srv.StripPrefixHandler("/dump/")
	for _, tc := range []struct {
		name, target, dest string
		signedIn           bool
		want               string
	}{
		{"file under a grant", "/dump/_grant/" + token + "/riley@example.com/deck/img/a.png", "style", false, "*"},
		{"public non-HTML file", "/dump/riley@example.com/site/app.js", "script", false, "*"},
		{"public HTML document", "/dump/riley@example.com/site/index.html", "document", false, ""},
		{"private file read with the cookie", "/dump/riley@example.com/deck/img/a.png", "image", true, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := fetch(h, tc.target, tc.dest, tc.signedIn)
			if got := w.Header().Get("Access-Control-Allow-Origin"); w.Code != http.StatusOK || got != tc.want {
				t.Fatalf("= %d, Access-Control-Allow-Origin %q, want 200 %q", w.Code, got, tc.want)
			}
			if got := w.Header().Get("Referrer-Policy"); got != "no-referrer" {
				t.Fatalf("Referrer-Policy = %q, want no-referrer", got)
			}
		})
	}
}

// A grant reads only below the page's directory, only for what a page loads, and only until it
// expires; a forged or altered one reads nothing.
func TestGrant_ReadsNothingElse(t *testing.T) {
	srv := grantServer(grantStore())
	start := time.Unix(1_800_000_000, 0)
	srv.now = func() time.Time { return start }
	token := srv.mintGrant("riley@example.com/deck")
	h := srv.StripPrefixHandler("/dump/")
	under := func(key string) string { return "/dump/_grant/" + token + "/" + key }

	if w := fetch(h, under("riley@example.com/deck/img/a.png"), "image", false); w.Code != http.StatusOK {
		t.Fatalf("own file = %d", w.Code)
	}
	if w := fetch(h, "/dump/riley@example.com/report.html", "document", true); w.Code != http.StatusOK {
		t.Fatalf("a page at the owner root, which no grant may cover, is served as it is = %d %q", w.Code, w.Header().Get("Location"))
	}
	for name, target := range map[string]string{
		"the owner's whole dump":  "/dump/_grant/" + srv.mintGrant("riley@example.com") + "/riley@example.com/deck/img/a.png",
		"a file named as the dir": "/dump/_grant/" + srv.mintGrant("/riley@example.com/deck") + "/riley@example.com/deck/img/a.png",
		"sibling directory":       under("riley@example.com/other/b.png"),
		"another owner":           under("mads@example.com/deck/img/a.png"),
		"climbing out":            under("riley@example.com/deck/../other/b.png"),
		"altered token":           "/dump/_grant/" + token + "x/riley@example.com/deck/img/a.png",
		"no expiry":               "/dump/_grant/" + token[strings.Index(token, "."):] + "/riley@example.com/deck/img/a.png",
		"an absolute key":         "/dump/_grant/" + token + "/%2F%2Fx/y",
	} {
		if w := fetch(h, target, "image", false); w.Code != http.StatusFound || !strings.HasPrefix(w.Header().Get("Location"), "/auth/login") {
			t.Errorf("%s = %d %q, want the login bounce", name, w.Code, w.Header().Get("Location"))
		}
	}
	for _, tc := range []struct {
		name, key, dest, mode string
	}{
		{"pasted into the address bar", "riley@example.com/deck/img/a.png", "document", ""},
		{"no fetch metadata", "riley@example.com/deck/img/a.png", "", ""},
		{"iframe destination", "riley@example.com/deck/img/a.png", "iframe", ""},
		{"frame destination", "riley@example.com/deck/img/a.png", "frame", ""},
		{"fencedframe destination", "riley@example.com/deck/img/a.png", "fencedframe", ""},
		{"object destination", "riley@example.com/deck/img/a.png", "object", ""},
		{"embed destination", "riley@example.com/deck/img/a.png", "embed", ""},
		{"navigate mode", "riley@example.com/deck/img/a.png", "image", "navigate"},
		{"HTML via unauthenticated grant", "riley@example.com/deck/index.html", "empty", "cors"},
		{"XHTML via unauthenticated grant", "riley@example.com/deck/page.xhtml", "empty", "cors"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if w := fetchWithMeta(h, under(tc.key), tc.dest, tc.mode, "", false); w.Code != http.StatusFound {
				t.Errorf("%s = %d, want the login bounce", tc.name, w.Code)
			}
		})
	}

	srv.now = func() time.Time { return start.Add(grantTTL) }
	if w := fetch(h, under("riley@example.com/deck/img/a.png"), "image", false); w.Code != http.StatusFound {
		t.Fatalf("expired grant = %d, want the login bounce", w.Code)
	}
	w := fetch(h, under("riley@example.com/deck/"), "document", true)
	if loc := w.Header().Get("Location"); w.Code != http.StatusFound || loc == under("riley@example.com/deck/") ||
		!strings.HasSuffix(loc, "/riley@example.com/deck/") {
		t.Fatalf("signed-in reopen of an expired grant = %d %q, want a fresh grant", w.Code, loc)
	}
}

// Only a signed-in navigation to a private HTML page, in a tab or a same-origin frame, is moved
// under a grant; anything else, and a gateway without a key, is served where it is.
func TestGrant_OnlyPrivatePagesRedirect(t *testing.T) {
	store := grantStore()
	store.seed("riley@example.com/deck/notes.txt", "notes", "text/plain", false)
	srv := grantServer(store)
	for name, tc := range map[string]struct{ key, dest, site string }{
		"agent read":                     {"riley@example.com/deck/", "", ""},
		"public page":                    {"riley@example.com/site/", "document", ""},
		"public page, same-origin frame": {"riley@example.com/site/", "iframe", "same-origin"},
		"plain text":                     {"riley@example.com/deck/notes.txt", "document", ""},
		"cross-site frame":               {"riley@example.com/deck/", "iframe", "cross-site"},
		"same-site frame":                {"riley@example.com/deck/", "iframe", "same-site"},
	} {
		if w := fetchWithMeta(srv.HostHandler(), "/"+tc.key, tc.dest, "", tc.site, true); w.Code != http.StatusOK {
			t.Errorf("%s = %d %q, want served in place", name, w.Code, w.Header().Get("Location"))
		}
	}
	srv.GrantKey = nil
	if w := fetch(srv.HostHandler(), "/riley@example.com/deck/", "document", true); w.Code != http.StatusOK {
		t.Fatalf("without a key = %d, want served in place", w.Code)
	}
}

// On the dump host the grant sits at the root and keeps the query.
func TestGrant_HostMount(t *testing.T) {
	w := fetch(grantServer(grantStore()).HostHandler(), "/riley@example.com/deck/index.html?slide=3", "document", true)
	loc := w.Header().Get("Location")
	if w.Code != http.StatusFound || !strings.HasPrefix(loc, "/_grant/") || !strings.HasSuffix(loc, "/riley@example.com/deck/index.html?slide=3") {
		t.Fatalf("host navigation = %d %q", w.Code, loc)
	}
}

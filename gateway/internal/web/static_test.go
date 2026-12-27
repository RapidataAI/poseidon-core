package web

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"
)

// Hashed assets are hard-cached, client routes fall back to the shell so a refresh survives, and a
// missing asset 404s: the service worker would cache the shell as the script and blank the dashboard.
func TestSPAHandlerFallback(t *testing.T) {
	content := fstest.MapFS{
		"index.html":          {Data: []byte("<!doctype html><div id=root>shell</div>")},
		"assets/index-abc.js": {Data: []byte("console.log(1)")},
		"favicon.svg":         {Data: []byte("<svg/>")},
	}
	h := SPAHandler(content, RuntimeConfig{})

	cases := []struct {
		path      string
		wantBody  string
		wantCache string
		wantCode  int
	}{
		{"/", "shell", "no-cache", 0},
		{"/board", "shell", "no-cache", 0},
		{"/chat/session-x", "shell", "no-cache", 0},
		{"/assets/index-abc.js", "console.log(1)", "public, max-age=31536000, immutable", 0},
		{"/assets/index-fromanotherbuild.js", "", "", http.StatusNotFound},
	}
	for _, tc := range cases {
		req := httptest.NewRequest(http.MethodGet, tc.path, nil)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if tc.wantCode != 0 {
			if rec.Code != tc.wantCode || strings.Contains(rec.Body.String(), "shell") {
				t.Fatalf("%s: status = %d body = %q, want %d without the shell", tc.path, rec.Code, rec.Body.String(), tc.wantCode)
			}
			continue
		}
		if rec.Code != http.StatusOK {
			t.Fatalf("%s: status = %d, want 200", tc.path, rec.Code)
		}
		if body := rec.Body.String(); !strings.Contains(body, tc.wantBody) {
			t.Fatalf("%s: body = %q, want to contain %q", tc.path, body, tc.wantBody)
		}
		if got := rec.Header().Get("Cache-Control"); got != tc.wantCache {
			t.Fatalf("%s: Cache-Control = %q, want %q", tc.path, got, tc.wantCache)
		}
	}
}

// The runtime config reaches the browser through the shell, on every path that
// serves it, and a shell without the placeholder is served as-is.
func TestSPAHandlerInjectsRuntimeConfig(t *testing.T) {
	shell := `<!doctype html><script id="poseidon-runtime-config" type="application/json">` +
		runtimeConfigPlaceholder + `</script>`
	cfg := RuntimeConfig{
		OTLPEndpoint:       "https://otlp.example.com/v1/traces",
		ResourceAttributes: "service.namespace=poseidon,deployment.environment=production",
		Modules:            []string{"notes"},
	}
	h := SPAHandler(fstest.MapFS{"index.html": {Data: []byte(shell)}}, cfg)

	for _, path := range []string{"/", "/index.html", "/board"} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		body := rec.Body.String()
		if strings.Contains(body, runtimeConfigPlaceholder) {
			t.Fatalf("%s: placeholder survived: %q", path, body)
		}
		if !strings.Contains(body, cfg.OTLPEndpoint) || !strings.Contains(body, "deployment.environment=production") ||
			!strings.Contains(body, `"modules":["notes"]`) {
			t.Fatalf("%s: config missing from shell: %q", path, body)
		}
	}
	rec := httptest.NewRecorder()
	SPAHandler(fstest.MapFS{"index.html": {Data: []byte(shell)}}, RuntimeConfig{}).
		ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	if !strings.Contains(rec.Body.String(), `"modules":[]`) {
		t.Fatalf("no modules must still be a list: the SPA reads a missing one as no module on: %q", rec.Body)
	}

	// A shell without the placeholder is passed through untouched rather than
	// rewritten by guesswork.
	plain := "<!doctype html><div id=root></div>"
	rec = httptest.NewRecorder()
	unsubstituted := SPAHandler(fstest.MapFS{"index.html": {Data: []byte(plain)}}, cfg)
	unsubstituted.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	if rec.Body.String() != plain {
		t.Fatalf("shell without placeholder = %q, want it unchanged", rec.Body.String())
	}
}

// An endpoint that tries to close the <script> element it is injected into must
// come out escaped: the config is server-supplied, but it is still data landing
// in a document.
func TestInjectRuntimeConfigEscapesMarkup(t *testing.T) {
	got := string(injectRuntimeConfig(
		[]byte("<script>"+runtimeConfigPlaceholder+"</script>"),
		RuntimeConfig{OTLPEndpoint: "</script><script>alert(1)</script>"},
	))
	if strings.Contains(got, "<script>alert(1)") {
		t.Fatalf("markup survived injection: %q", got)
	}
}

// The PWA handler must serve only the allowlisted files (with the right content
// type for .webmanifest/.js), and 404 anything else rather than leaking the SPA
// shell — it's mounted outside RequireAuth, so the surface must stay tight.
func TestPWAAssetHandler(t *testing.T) {
	content := fstest.MapFS{
		"manifest.webmanifest": {Data: []byte(`{"name":"Poseidon"}`)},
		"sw.js":                {Data: []byte("self.addEventListener('fetch',()=>{})")},
		"icon-192.png":         {Data: []byte("\x89PNG")},
		"index.html":           {Data: []byte("shell")},
	}
	h := PWAAssetHandler(content)

	cases := []struct {
		path        string
		wantStatus  int
		wantType    string
		wantBodyHas string
	}{
		{"/manifest.webmanifest", 200, "application/manifest+json", "Poseidon"},
		{"/sw.js", 200, "text/javascript; charset=utf-8", "addEventListener"},
		{"/icon-192.png", 200, "", "PNG"},
		{"/index.html", 404, "", ""},   // not allowlisted → no SPA leak
		{"/../secret", 404, "", ""},    // traversal → 404
		{"/icon-999.png", 404, "", ""}, // unknown icon → 404
	}
	for _, tc := range cases {
		req := httptest.NewRequest(http.MethodGet, tc.path, nil)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != tc.wantStatus {
			t.Fatalf("%s: status = %d, want %d", tc.path, rec.Code, tc.wantStatus)
		}
		if tc.wantStatus != 200 {
			continue
		}
		if tc.wantType != "" {
			if got := rec.Header().Get("Content-Type"); got != tc.wantType {
				t.Fatalf("%s: Content-Type = %q, want %q", tc.path, got, tc.wantType)
			}
		}
		if !strings.Contains(rec.Body.String(), tc.wantBodyHas) {
			t.Fatalf("%s: body = %q, want to contain %q", tc.path, rec.Body.String(), tc.wantBodyHas)
		}
	}
}

// The shell and /build-id must agree, or every tab reloads on every navigation.
func TestBuildIDMatchesShell(t *testing.T) {
	shell := `<script id="poseidon-runtime-config" type="application/json">` + runtimeConfigPlaceholder + `</script>`
	content := fstest.MapFS{"index.html": {Data: []byte(shell)}}

	rec := httptest.NewRecorder()
	BuildIDHandler(content).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/build-id", nil))
	id := rec.Body.String()
	if len(id) != 16 {
		t.Fatalf("build id = %q, want 16 hex chars", id)
	}
	if got := rec.Header().Get("Cache-Control"); got != "no-store" {
		t.Fatalf("Cache-Control = %q, want no-store", got)
	}

	rec = httptest.NewRecorder()
	SPAHandler(content, RuntimeConfig{}).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	if !strings.Contains(rec.Body.String(), `"buildId":"`+id+`"`) {
		t.Fatalf("shell %q does not carry build id %q", rec.Body.String(), id)
	}
}

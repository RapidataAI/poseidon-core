package web

import (
	"bytes"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"encoding/json"
	"io/fs"
	"net/http"
	"strings"
	"time"
)

// distFS holds the built React dashboard (frontend/ → vite build →
// gateway/internal/web/dist). `all:` so the committed dist/.gitkeep keeps the
// embed valid even when no frontend build has run (e.g. `go test` in CI before
// the Docker frontend stage); a real build overwrites it with index.html +
// hashed assets.
//
//go:embed all:dist
var distFS embed.FS

// RuntimeConfig is what the dashboard cannot know at build time. One gateway
// image is deployed to every environment, so anything that differs per
// environment has to arrive with the document rather than be baked into the
// bundle by Vite.
type RuntimeConfig struct {
	// OTLPEndpoint is the public OTLP/HTTP traces URL the browser posts spans to (e.g.
	// https://otlp.example.com/v1/traces), not the in-cluster collector; empty disables them.
	OTLPEndpoint string `json:"otlpEndpoint"`
	// ResourceAttributes is OTEL_RESOURCE_ATTRIBUTES verbatim, so the browser's
	// spans carry the same service.namespace / deployment.environment /
	// service.version as every Go binary's — one Helm value, one contract.
	ResourceAttributes string `json:"resourceAttributes"`
	// BuildID is set by the handler, not the caller: the open tab compares it
	// against /build-id to notice a deploy.
	BuildID string `json:"buildId"`
	// Modules are the feature modules enabled and running on this deployment. Always a list: the SPA
	// runs no module without one.
	Modules []string `json:"modules"`
	// FailedModules are enabled feature modules that failed gateway boot.
	FailedModules []string `json:"failedModules,omitempty"`
	// DefaultHarness is what a spawn naming no agent runs (POSEIDON_DEFAULT_HARNESS).
	DefaultHarness string `json:"defaultHarness"`
	// Harnesses are the harnesses this gateway serves, so the SPA can launch one no dashboard module describes.
	Harnesses []RuntimeHarness `json:"harnesses,omitempty"`
}

// RuntimeHarness is what the SPA needs to launch a served harness.
type RuntimeHarness struct {
	ID           string `json:"id"`
	DefaultModel string `json:"defaultModel,omitempty"`
}

// runtimeConfigPlaceholder is the token frontend/index.html ships and this package substitutes;
// the Vite dev server swaps in only a module list, so it runs with telemetry off.
const runtimeConfigPlaceholder = "__POSEIDON_RUNTIME_CONFIG__"

// Dist is the dashboard build embedded in this package.
func Dist() fs.FS {
	sub, err := fs.Sub(distFS, "dist")
	if err != nil {
		panic("web: dist embed missing: " + err.Error())
	}
	return sub
}

// SPAHandler serves the dashboard build in content. Hashed assets under /assets/ are
// cached immutably; any path without its own file falls back to index.html so
// client-side routes (/board, /chat/:id) and refreshes resolve to the SPA shell.
func SPAHandler(content fs.FS, cfg RuntimeConfig) http.Handler {
	index, _ := fs.ReadFile(content, "index.html")
	cfg.BuildID = buildID(content)
	if cfg.Modules == nil {
		cfg.Modules = []string{}
	}
	index = injectRuntimeConfig(index, cfg)
	fileServer := http.FileServer(http.FS(content))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := strings.TrimPrefix(r.URL.Path, "/")
		// index.html is served from the substituted copy on every path that
		// resolves to the shell, including its own name — the raw file on disk
		// still carries the placeholder.
		if p == "" || p == "index.html" {
			serveHTML(w, r, "index.html", index)
			return
		}
		f, err := content.Open(p)
		if err != nil {
			// A hashed asset this build lacks (a peer pod mid-rollout named it) must 404: the shell
			// served as 200 there is cached by the service worker as that script and blanks the page.
			if strings.HasPrefix(p, "assets/") {
				http.NotFound(w, r)
				return
			}
			serveHTML(w, r, "index.html", index)
			return
		}
		_ = f.Close()
		if strings.HasPrefix(p, "assets/") {
			// Vite emits content-hashed filenames — safe to cache hard.
			w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
		} else {
			w.Header().Set("Cache-Control", "no-cache")
		}
		fileServer.ServeHTTP(w, r)
	})
}

// injectRuntimeConfig substitutes cfg into the shell's placeholder. A build
// without the placeholder is returned untouched, and so is one whose config
// fails to encode — either way the dashboard reads no runtime config, so it
// runs with telemetry off and no module on.
//
// json.Marshal escapes <, > and & to their \u form, so a value can't close the
// <script> element it lands in.
func injectRuntimeConfig(index []byte, cfg RuntimeConfig) []byte {
	placeholder := []byte(runtimeConfigPlaceholder)
	if !bytes.Contains(index, placeholder) {
		return index
	}
	encoded, err := json.Marshal(cfg)
	if err != nil {
		return index
	}
	return bytes.Replace(index, placeholder, encoded, 1)
}

// buildID fingerprints the raw shell, which names every hashed asset, so it
// changes exactly when the frontend does. Empty when no build is embedded.
func buildID(content fs.FS) string {
	index, err := fs.ReadFile(content, "index.html")
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(index)
	return hex.EncodeToString(sum[:8])
}

// BuildIDHandler serves the build's ID, unauthenticated so a tab whose
// session expired still learns it is stale.
func BuildIDHandler(content fs.FS) http.Handler {
	id := []byte(buildID(content))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		_, _ = w.Write(id)
	})
}

func serveHTML(w http.ResponseWriter, r *http.Request, name string, body []byte) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("X-Frame-Options", "DENY")
	w.Header().Set("Content-Security-Policy", "frame-ancestors 'none'")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Referrer-Policy", "strict-origin-when-cross-origin")
	http.ServeContent(w, r, name, time.Time{}, bytes.NewReader(body))
}

// PWAFiles are the dist-root files that make the dashboard an installable PWA.
// They must be reachable WITHOUT auth: the browser fetches a manifest, service
// worker and their icons without the session cookie (manifest/SW fetches
// default to no-credentials), so routing them through RequireAuth would 302
// them to the login page and the install would silently fail — the same reason
// the favicon is inlined in index.html. They hold no secrets, exactly like
// /install and /health, so they're mounted outside RequireAuth in gateway/server.
var PWAFiles = []string{
	"/manifest.webmanifest",
	"/sw.js",
	"/icon-192.png",
	"/icon-512.png",
	"/apple-touch-icon.png",
}

// pwaContentType pins the content type for the two files Go's mime table can't
// infer correctly; the icons resolve from their .png extension.
var pwaContentType = map[string]string{
	"manifest.webmanifest": "application/manifest+json",
	"sw.js":                "text/javascript; charset=utf-8",
}

// PWAAssetHandler serves PWAFiles from the build, unauthenticated. Anything outside PWAFiles 404s
// rather than falling back to the SPA shell, keeping this a tight, secret-free surface.
func PWAAssetHandler(content fs.FS) http.Handler {
	allowed := make(map[string]bool, len(PWAFiles))
	for _, p := range PWAFiles {
		allowed[strings.TrimPrefix(p, "/")] = true
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		name := strings.TrimPrefix(r.URL.Path, "/")
		if !allowed[name] {
			http.NotFound(w, r)
			return
		}
		body, err := fs.ReadFile(content, name)
		if err != nil {
			// No build present (e.g. `go test` before the frontend stage) — 404.
			http.NotFound(w, r)
			return
		}
		if ct := pwaContentType[name]; ct != "" {
			w.Header().Set("Content-Type", ct)
		}
		if name == "sw.js" {
			// The SW must revalidate so a new scope/handler rolls out promptly.
			w.Header().Set("Cache-Control", "no-cache")
		} else {
			w.Header().Set("Cache-Control", "public, max-age=3600")
		}
		http.ServeContent(w, r, name, time.Time{}, bytes.NewReader(body))
	})
}

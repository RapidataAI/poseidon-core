package modhost

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/RapidataAI/poseidon-core/pkg/moduleapi/moduletest"

	"github.com/RapidataAI/poseidon-core/gateway/internal/auth"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
)

func linksModule() fakeModule {
	return fakeModule{man: manifest("links", moduleapi.Paths{Dashboard: []string{"/api/links"}, Page: []string{"/auth/links/callback"}}),
		provision: func(h moduleapi.Host) error {
			h.Dashboard().HandleFunc("/api/links", echoViewer)
			h.Dashboard().HandleFunc("/api/links/", echoViewer)
			h.Page().HandleFunc("/api/links/{id}/connect", echoViewer)
			h.Page().HandleFunc("/auth/links/callback", echoViewer)
			return nil
		}}
}

// tagAuth answers 401 tagged with which surface's auth refused an anonymous request.
func tagAuth(tag string) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			u := r.Header.Get("X-User")
			if u == "" {
				http.Error(w, tag, http.StatusUnauthorized)
				return
			}
			next.ServeHTTP(w, r.WithContext(auth.WithUser(r.Context(), &auth.User{Email: u})))
		})
	}
}

// A page route gets the page auth (the dashboard's when none is set, never none) and the API
// beside it keeps the dashboard's; both stay under the gateway patterns core registered.
func TestPageRoutesGoBehindThePageAuth(t *testing.T) {
	h, err := newListed(Config{Modules: []moduleapi.Module{linksModule()}, Log: quiet})
	if err != nil {
		t.Fatal(err)
	}
	h.Provision(context.Background(), Services{Authz: moduletest.AllowAll{}})
	mux := http.NewServeMux()
	h.Mount(mux, Surfaces{Dashboard: tagAuth("api"), Page: tagAuth("page"), Agent: pass})
	if h.byID["links"].status() != StatusOK {
		t.Fatalf("the module failed: %v", h.byID["links"].status())
	}
	for target, want := range map[string]string{
		"GET /api/links":               "api",
		"DELETE /api/links/x":          "api",
		"GET /api/links/x/connect":     "page",
		"POST /api/links/x/connect":    "page",
		"GET /api/links/x/y/connect":   "api",
		"GET /auth/links/callback?c=1": "page",
	} {
		method, path, _ := strings.Cut(target, " ")
		if w := serve(mux, method, path, nil); w.Code != http.StatusUnauthorized || strings.TrimSpace(w.Body.String()) != want {
			t.Errorf("%s anonymous = %d %q, want %s's auth", target, w.Code, w.Body, want)
		}
	}
	fallback, err := newListed(Config{Modules: []moduleapi.Module{linksModule()}, Log: quiet})
	if err != nil {
		t.Fatal(err)
	}
	fallback.Provision(context.Background(), Services{Authz: moduletest.AllowAll{}})
	noPage := http.NewServeMux()
	fallback.Mount(noPage, Surfaces{Dashboard: tagAuth("api"), Agent: pass})
	for _, path := range []string{"/api/links/x/connect", "/auth/links/callback"} {
		if w := serve(noPage, "GET", path, nil); w.Code != http.StatusUnauthorized || strings.TrimSpace(w.Body.String()) != "api" {
			t.Errorf("without a Page middleware GET %s = %d %q, want the dashboard's auth", path, w.Code, w.Body)
		}
	}
	w := serve(mux, "GET", "/api/links/x/connect", map[string]string{"X-User": "a@example.com"})
	if !strings.Contains(w.Body.String(), `"Surface":"page"`) || !strings.Contains(w.Body.String(), `"id":"x"`) {
		t.Fatalf("signed-in connect = %d %s", w.Code, w.Body)
	}
	for target, want := range map[string]string{
		"GET /api/links/x/connect":   "/api/links/",
		"GET /auth/links/callback":   "/auth/links/callback",
		"GET /api/links":             "/api/links",
		"GET /auth/links/callback/x": "/auth/links/callback/",
	} {
		method, path, _ := strings.Cut(target, " ")
		if _, pattern := mux.Handler(httptest.NewRequest(method, path, nil)); pattern != want {
			t.Errorf("%s: gateway pattern = %q, want %q", target, pattern, want)
		}
	}
}

func TestPageSubtreeRouteWinsOverDashboardSubtree(t *testing.T) {
	mod := fakeModule{
		man: manifest("pages", moduleapi.Paths{Dashboard: []string{"/api/pages"}}),
		provision: func(h moduleapi.Host) error {
			h.Dashboard().HandleFunc("/api/pages/", echoViewer)
			h.Dashboard().HandleFunc("GET /api/pages/{id}", echoViewer)
			h.Page().HandleFunc("GET /api/pages/view/", echoViewer)
			h.Page().HandleFunc("/api/pages/connect", echoViewer)
			return nil
		},
	}
	h, err := newListed(Config{Modules: []moduleapi.Module{mod}, Log: quiet})
	if err != nil {
		t.Fatal(err)
	}
	h.Provision(context.Background(), Services{Authz: moduletest.AllowAll{}})
	mux := http.NewServeMux()
	h.Mount(mux, Surfaces{Dashboard: tagAuth("api"), Page: tagAuth("page"), Agent: pass})
	if h.byID["pages"].status() != StatusOK {
		t.Fatalf("the module failed: %v", h.byID["pages"].status())
	}
	for target, want := range map[string]string{
		"GET /api/pages/view/123": "page",
		"GET /api/pages/view/":    "page",
		"GET /api/pages/view":     "api",
		"GET /api/pages/connect":  "page",
		"POST /api/pages/connect": "page",
		"GET /api/pages/other":    "api",
	} {
		method, path, _ := strings.Cut(target, " ")
		if w := serve(mux, method, path, nil); w.Code != http.StatusUnauthorized || strings.TrimSpace(w.Body.String()) != want {
			t.Errorf("%s anonymous = %d %q, want %s's auth", target, w.Code, w.Body, want)
		}
	}
	if w := serve(mux, "GET", "/api/pages/view/123", map[string]string{"X-User": "a@example.com"}); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"Surface":"page"`) {
		t.Fatalf("signed-in subtree = %d %s", w.Code, w.Body)
	}
}

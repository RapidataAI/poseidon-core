package modhost

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/RapidataAI/poseidon-core/pkg/moduleapi/moduletest"

	"github.com/RapidataAI/poseidon-core/gateway/internal/hostroute"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
)

// filesURLEnv is a constant so hack/check-env-example.sh does not take it for a gateway setting.
const filesURLEnv = "FILES_PUBLIC_URL"

func filesModule(register func(h moduleapi.Host) error) fakeModule {
	man := manifest("files", moduleapi.Paths{Public: []string{"/files"}})
	man.HostEnv = []string{filesURLEnv}
	return fakeModule{man: man, provision: register}
}

// A public route is reached with no core auth in front and no Viewer: the module gates it.
func TestPublicRoutesGetNoCoreAuth(t *testing.T) {
	m := filesModule(func(h moduleapi.Host) error {
		h.Public().HandleFunc("/files/", echoViewer)
		return nil
	})
	h, err := newListed(Config{Modules: []moduleapi.Module{m}, Log: quiet})
	if err != nil {
		t.Fatal(err)
	}
	h.Provision(context.Background(), Services{Authz: moduletest.AllowAll{}})
	var coreAuthRan atomic.Int32
	deny := func(http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			coreAuthRan.Add(1)
			http.Error(w, "core auth", http.StatusUnauthorized)
		})
	}
	mux := http.NewServeMux()
	h.Mount(mux, Surfaces{Dashboard: deny, Agent: deny})

	if w := serve(mux, "GET", "/files/a@example.com/x.html", nil); w.Code != http.StatusOK ||
		!strings.Contains(w.Body.String(), `"ok":false`) {
		t.Fatalf("public route = %d %s, want 200 without a viewer", w.Code, w.Body)
	}
	if w := serve(mux, "GET", "/files", nil); w.Code/100 != 3 || w.Header().Get("Location") != "/files/" {
		t.Fatalf("/files = %d %q, want the module mux's redirect to /files/", w.Code, w.Header().Get("Location"))
	}
	if n := coreAuthRan.Load(); n != 0 {
		t.Fatalf("core auth ran %d times in front of a public route", n)
	}
	for _, tc := range []struct {
		disabled string
		fail     bool
		status   int
		code     string
	}{
		{"files", false, http.StatusNotFound, "module_disabled"},
		{"", true, http.StatusServiceUnavailable, "module_unavailable"},
	} {
		m := filesModule(func(h moduleapi.Host) error {
			h.Public().HandleFunc("/files/", echoViewer)
			if tc.fail {
				return errors.New("no bucket")
			}
			return nil
		})
		_, mux, _ := boot(t, map[string]string{unlisted: tc.disabled}, m)
		for _, path := range []string{"/files", "/files/a@example.com/x.html"} {
			want := `{"error":"` + tc.code + `","module":"files"}`
			if w := serve(mux, "GET", path, nil); w.Code != tc.status || strings.TrimSpace(w.Body.String()) != want {
				t.Errorf("disabled=%q fail=%v %s = %d %s", tc.disabled, tc.fail, path, w.Code, w.Body)
			}
		}
	}
}

// A disabled or failed module's own host (Manifest.HostEnv) answers like its prefixes, except
// /auth/; with no URL set, or one the gateway refuses, the host is left to the mux.
func TestADisabledOrFailedModulesHostAnswersLikeItsPrefixes(t *testing.T) {
	for _, tc := range []struct {
		name, disabled, url string
		fail                bool
		status              int
		body                string
	}{
		{"on", "", "https://files.example.com", false, http.StatusOK, "files"},
		{"off", "files", "https://files.example.com", false, http.StatusNotFound, `{"error":"module_disabled","module":"files"}`},
		{"failed", "", "files.example.com", true, http.StatusServiceUnavailable, `{"error":"module_unavailable","module":"files"}`},
		{"off without a URL", "files", "", false, http.StatusOK, "mux"},
		{"off on the gateway's host", "files", "https://poseidon.example", false, http.StatusOK, "mux"},
	} {
		m := filesModule(func(h moduleapi.Host) error {
			if host := urlHost(h.Getenv(filesURLEnv)); host != "" {
				h.Hosts().Host(host, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "files") }))
			}
			if tc.fail {
				return errors.New("boom")
			}
			return nil
		})
		h, err := newListed(Config{Modules: []moduleapi.Module{m}, Log: quiet,
			Getenv: env(map[string]string{unlisted: tc.disabled, filesURLEnv: tc.url})})
		if err != nil {
			t.Fatal(err)
		}
		routes := &hostroute.Routes{Own: []string{"poseidon.example"}}
		h.Provision(context.Background(), Services{Authz: moduletest.AllowAll{}, Hosts: routes})
		mux := http.NewServeMux()
		mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "mux") })
		h.Mount(mux, Surfaces{Dashboard: pass, Agent: pass})
		served := routes.Wrap(mux)
		get := func(host, path string) *httptest.ResponseRecorder {
			w := httptest.NewRecorder()
			served.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "http://"+host+path, nil))
			return w
		}
		host := urlHost(tc.url)
		if host == "" {
			host = "files.example.com"
		}
		if w := get(host, "/a@example.com/x.html"); w.Code != tc.status || strings.TrimSpace(w.Body.String()) != tc.body {
			t.Errorf("%s: %s = %d %s, want %d %s", tc.name, host, w.Code, w.Body, tc.status, tc.body)
		}
		if w := get(host, "/auth/login"); w.Body.String() != "mux" {
			t.Errorf("%s: /auth/login on the module's host = %q, want the gateway's", tc.name, w.Body)
		}
	}
}

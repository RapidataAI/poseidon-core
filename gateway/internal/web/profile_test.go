package web

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/RapidataAI/poseidon-core/gateway/internal/auth"
	"github.com/RapidataAI/poseidon-core/gateway/internal/packs"
)

func TestHandlePackFile(t *testing.T) {
	root := t.TempDir()
	p := filepath.Join(root, "orgs", "example", "skills", "metrics", "SKILL.md")
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte("---\nname: metrics\ndescription: d\n---\nbody\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	h := newTestHandler(t)
	withPacks(h, nil, h.members, packs.LoadCatalog(root))

	get := func(path string, signedIn bool) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		if signedIn {
			req = req.WithContext(auth.WithUser(req.Context(), &auth.User{ID: testUserID("sam@example.com"), Email: "sam@example.com"}))
		}
		w := httptest.NewRecorder()
		h.HandlePackFile(w, req)
		return w
	}
	if w := get("/api/packs/org/example/files/skills/metrics/SKILL.md", true); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "body") {
		t.Errorf("read = %d %q", w.Code, w.Body.String())
	}
	if w := get("/api/packs/org/example/files/skills/metrics/SKILL.md", false); w.Code != http.StatusUnauthorized {
		t.Errorf("anonymous = %d, want 401", w.Code)
	}
	for _, bad := range []string{
		"/api/packs/org/example/skills/metrics/SKILL.md",
		"/api/packs/org/example/files/../../../../etc/passwd",
		"/api/packs/org/other/files/skills/metrics/SKILL.md",
	} {
		if w := get(bad, true); w.Code != http.StatusNotFound {
			t.Errorf("%s = %d, want 404", bad, w.Code)
		}
	}
}

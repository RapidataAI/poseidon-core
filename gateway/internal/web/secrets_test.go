package web

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/RapidataAI/poseidon-core/gateway/internal/auth"
	"github.com/RapidataAI/poseidon-core/gateway/internal/db/dbtest"
	"github.com/RapidataAI/poseidon-core/gateway/internal/packs"
	"github.com/RapidataAI/poseidon-core/gateway/internal/secrets"
	"github.com/RapidataAI/poseidon-core/pkg/k8stest"
)

type adminDir struct{}

func (adminDir) Can(context.Context, string, moduleapi.Permission) bool { return true }

func TestHandleSecrets(t *testing.T) {
	managed := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "poseidon-org-env", Namespace: "poseidon"},
		Data: map[string][]byte{"SENTRY_ACCESS_TOKEN": []byte("org-sentry-token-3f9a")}}
	k8s := k8stest.NewClient(managed)
	h := &Handler{deps: &deps{members: packs.NewStore(dbtest.OpenDB(t))}}
	store := secrets.NewStore(k8s, "poseidon", adminDir{})
	store.ManagedSecret = "poseidon-org-env"
	h.secrets = store

	call := func(method, path, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req = req.WithContext(auth.WithUser(req.Context(), &auth.User{ID: testUserID("jordan@example.com"), Email: "jordan@example.com", Name: "Jordan"}))
		w := httptest.NewRecorder()
		h.HandleSecrets(w, req)
		return w
	}

	if w := call(http.MethodPut, "/api/secrets/user/SENTRY_ACCESS_TOKEN", `{"value":"my-sentry-token-0d4e"}`); w.Code != http.StatusOK ||
		!strings.Contains(w.Body.String(), "••••0d4e") {
		t.Fatalf("put = %d %s", w.Code, w.Body)
	}
	if w := call(http.MethodPut, "/api/secrets/org/SENTRY_ACCESS_TOKEN", `{"value":"x"}`); w.Code != http.StatusConflict {
		t.Errorf("managed org name = %d, want 409", w.Code)
	}
	if w := call(http.MethodPut, "/api/secrets/user/POSEIDON_AUTH_TOKEN", `{"value":"x"}`); w.Code != http.StatusBadRequest {
		t.Errorf("reserved name = %d, want 400", w.Code)
	}
	w := call(http.MethodGet, "/api/secrets", "")
	var out struct {
		Secrets []secrets.Entry `json:"secrets"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil || len(out.Secrets) != 2 {
		t.Fatalf("list = %d %s", w.Code, w.Body)
	}
	if !out.Secrets[0].Winning || out.Secrets[0].Layer != "user" || out.Secrets[1].Source != secrets.SourceManaged {
		t.Errorf("list = %+v", out.Secrets)
	}
	if strings.Contains(w.Body.String(), "my-sentry-token") {
		t.Error("the list must never carry a value")
	}
}

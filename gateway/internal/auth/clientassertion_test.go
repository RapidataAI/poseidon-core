package auth

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/oauth2"
)

func TestClientAssertion_SentOnRefreshAndReadFresh(t *testing.T) {
	var forms []map[string]string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseForm(); err != nil {
			t.Error(err)
		}
		if _, _, basic := r.BasicAuth(); basic {
			t.Error("assertion clients must not send a Basic header")
		}
		forms = append(forms, map[string]string{
			"client_id": r.Form.Get("client_id"), "type": r.Form.Get("client_assertion_type"),
			"assertion": r.Form.Get("client_assertion"), "refresh_token": r.Form.Get("refresh_token"),
		})
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"access_token": "at", "token_type": "Bearer", "refresh_token": "rt-next"})
	}))
	t.Cleanup(srv.Close)

	file := filepath.Join(t.TempDir(), "token")
	write := func(v string) {
		if err := os.WriteFile(file, []byte(v+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("jwt-1")

	h, store, clk := sessionHandler(t)
	h.oauth2Config = oauth2.Config{ClientID: "poseidon", Endpoint: oauth2.Endpoint{TokenURL: srv.URL, AuthStyle: oauth2.AuthStyleInParams}}
	h.tokenClient = &http.Client{Transport: assertionTransport{base: http.DefaultTransport, tokenURL: srv.URL, file: file}}
	signIn(t, h, &User{Sub: "s1", Email: "ana@example.com"}, "rt-1")

	clk.advance(DefaultSessionConfig.RevalidateInterval + 1)
	h.revalidateDue(context.Background())
	write("jwt-2")
	clk.advance(DefaultSessionConfig.RevalidateInterval + 1)
	h.revalidateDue(context.Background())

	if len(forms) != 2 {
		t.Fatalf("token endpoint saw %d requests, want 2", len(forms))
	}
	for i, want := range []map[string]string{
		{"client_id": "poseidon", "type": assertionTypeJWTBearer, "assertion": "jwt-1", "refresh_token": "rt-1"},
		{"client_id": "poseidon", "type": assertionTypeJWTBearer, "assertion": "jwt-2", "refresh_token": "rt-next"},
	} {
		for k, v := range want {
			if forms[i][k] != v {
				t.Errorf("request %d: %s = %q, want %q", i+1, k, forms[i][k], v)
			}
		}
	}
	if len(store.rows) != 1 {
		t.Fatal("the session did not survive its refreshes")
	}
}

func TestClientAssertion_MissingFileFailsTheRequest(t *testing.T) {
	tr := assertionTransport{base: http.DefaultTransport, tokenURL: "http://idp.invalid/token", file: filepath.Join(t.TempDir(), "absent")}
	req := httptest.NewRequest(http.MethodPost, "http://idp.invalid/token", nil)
	req.Body = http.NoBody
	if _, err := tr.RoundTrip(req); err == nil {
		t.Fatal("a token request went out without its assertion")
	}
}

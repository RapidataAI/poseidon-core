package modsettings

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/RapidataAI/poseidon-core/gateway/internal/auth"
	"github.com/RapidataAI/poseidon-core/gateway/internal/chatstore"
	"github.com/RapidataAI/poseidon-core/gateway/internal/db/dbtest"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi/moduletest"
)

// watchManager gives manager the permission on module watch alone.
type watchManager struct {
	moduletest.Authz
	manager string
}

func (p watchManager) Can(ctx context.Context, userID string, c moduleapi.Permission) bool {
	return userID == p.manager || p.Authz.Can(ctx, userID, c)
}

func (p watchManager) CanOn(ctx context.Context, userID string, c moduleapi.Permission, resource string) bool {
	return userID == p.manager && resource == "watch" || p.Authz.CanOn(ctx, userID, c, resource)
}

func TestModuleSettings(t *testing.T) {
	ctx, database := context.Background(), dbtest.OpenDB(t)
	user := func(email string) string {
		id, err := chatstore.New(database).EnsureUser(ctx, email, email)
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	admin, manager := user("settings-admin@example.com"), user("settings-manager@example.com")
	if _, err := database.Pool.Exec(ctx, "DELETE FROM module_settings"); err != nil {
		t.Fatal(err)
	}
	editable := []moduleapi.Setting{
		{Env: "LIMIT", Kind: moduleapi.SettingInt, Default: "5", Min: "0", Max: "9", Label: "Limit", Editable: true},
		{Env: "SPACES", Kind: moduleapi.SettingList, Default: "a", Label: "Spaces", Editable: true},
		{Env: "FIXED", Kind: moduleapi.SettingInt, Default: "1"},
	}
	helm := map[string]string{}
	store := NewStore(database)
	h := Handler{Store: store, Getenv: func(k string) string { return helm[k] }, Policy: watchManager{moduletest.Authz{Admins: []string{admin}}, manager},
		Modules: func() []Module {
			return []Module{{ID: "watch", Title: "Watch", Settings: editable}, {ID: "plain", Title: "Plain", Settings: editable[2:]},
				{ID: "broken", Title: "Broken", Failed: true, Settings: editable}}
		}}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/settings/modules", h.List)
	mux.HandleFunc("PUT /api/settings/modules/{id}", h.Save)
	do := func(user, method, path, body string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, "/api/settings/modules"+path, strings.NewReader(body))
		r = r.WithContext(auth.WithUser(ctx, &auth.User{ID: user, Email: "Settings-Admin@example.com"}))
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, r)
		return w
	}
	var logs bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	t.Cleanup(func() { slog.SetDefault(prev) })

	for _, tc := range []struct {
		name, user, module, body string
		want                     int
		limit                    string // what the module's rows hold for LIMIT afterwards, "-" for no row
	}{
		{"not an admin", "someone", "watch", `{"LIMIT":"3"}`, http.StatusForbidden, "-"},
		{"another module's manager", manager, "broken", `{"LIMIT":null}`, http.StatusForbidden, "-"},
		{"an unknown module", admin, "gone", `{"LIMIT":"3"}`, http.StatusNotFound, "-"},
		{"a setting nobody may edit", admin, "watch", `{"FIXED":"3"}`, http.StatusBadRequest, "-"},
		{"nothing to save", admin, "watch", `{}`, http.StatusBadRequest, "-"},
		{"not text", admin, "watch", `{"LIMIT":3}`, http.StatusBadRequest, "-"},
		{"one bad value saves nothing", admin, "watch", `{"SPACES":"b","LIMIT":"10"}`, http.StatusBadRequest, "-"},
		{"several at once", admin, "watch", `{"SPACES":"","LIMIT":"3"}`, http.StatusNoContent, "3"},
		{"its manager over an earlier save", manager, "watch", `{"LIMIT":"0"}`, http.StatusNoContent, "0"},
		{"a value for a failed module", admin, "broken", `{"LIMIT":"3"}`, http.StatusConflict, "-"},
		{"a reset of a failed module", admin, "broken", `{"LIMIT":null}`, http.StatusNoContent, "-"},
	} {
		if w := do(tc.user, http.MethodPut, "/"+tc.module, tc.body); w.Code != tc.want {
			t.Errorf("%s: PUT = %d %s, want %d", tc.name, w.Code, w.Body, tc.want)
		}
		got, ok := store.Module(tc.module)["LIMIT"]
		if !ok {
			got = "-"
		}
		if got != tc.limit {
			t.Errorf("%s: LIMIT = %s, want %s", tc.name, got, tc.limit)
		}
	}
	if got, ok := store.Module("watch")["SPACES"]; !ok || got != "" {
		t.Errorf("an empty list was not saved: %q, %v", got, ok)
	}
	if s := logs.String(); !strings.Contains(s, "settings=LIMIT,SPACES") || strings.Contains(s, "LIMIT=3") {
		t.Errorf("the audit line lacks the keys or holds a value:\n%s", s)
	}

	// The list reads the table: another replica's row over its bound shows as ignored, and a Helm value covers one.
	if _, err := database.Pool.Exec(ctx, "UPDATE module_settings SET value = '99' WHERE key = 'LIMIT'"); err != nil {
		t.Fatal(err)
	}
	helm["SPACES"] = "helm"
	w := do(admin, http.MethodGet, "", "")
	var got []moduleView
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil || len(got) != 2 || !got[1].Failed || len(got[0].Settings) != 2 {
		t.Fatalf("GET = %d %s", w.Code, w.Body)
	}
	limit, spaces := got[0].Settings[0], got[0].Settings[1]
	if limit.Value != "5" || limit.Source != moduleapi.SourceDefault || limit.Saved == nil || limit.Saved.Invalid == "" ||
		limit.Saved.By != "settings-manager@example.com" {
		t.Errorf("an invalid row lists as %+v", limit)
	}
	if spaces.Value != "helm" || spaces.Source != moduleapi.SourceHelm || spaces.Saved == nil || spaces.Saved.Value != "" {
		t.Errorf("a row under Helm lists as %+v", spaces)
	}
	if w := do(manager, http.MethodGet, "", ""); !strings.Contains(w.Body.String(), `"id":"watch"`) ||
		strings.Contains(w.Body.String(), `"id":"broken"`) {
		t.Errorf("one module's manager lists %s", w.Body)
	}
	if w := do("someone", http.MethodGet, "", ""); w.Code != http.StatusForbidden {
		t.Errorf("GET without the permission = %d", w.Code)
	}

	// A failed refresh keeps the rows it had.
	gone, cancel := context.WithCancel(ctx)
	cancel()
	if err := store.Refresh(gone); err == nil || store.Module("watch")["LIMIT"] != "99" {
		t.Errorf("after a failed refresh (%v) LIMIT = %q", err, store.Module("watch")["LIMIT"])
	}
}

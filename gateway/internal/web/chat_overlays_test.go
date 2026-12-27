package web

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/RapidataAI/poseidon-core/gateway/internal/chatstore"
	"github.com/RapidataAI/poseidon-core/gateway/internal/db/dbtest"
	"github.com/RapidataAI/poseidon-core/gateway/internal/extpoints"
	"github.com/RapidataAI/poseidon-core/pkg/ids"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
)

// A module's chat overlay reaches every row of GET /api/chats, and its chat verbs are served
// under /api/chats/{id}/ beside core's, which keep their own methods.
func TestChatOverlaysAndActionsIntegration(t *testing.T) {
	ctx := context.Background()
	database := dbtest.OpenDB(t)
	h, _ := newWebTest(t, withoutCoreSeams())
	store := chatstore.New(database)
	withChatStore(h, store)
	author, err := store.EnsureUser(ctx, "overlay@example.com", "Overlay")
	if err != nil {
		t.Fatal(err)
	}
	chatID, err := store.EnsureChatBySourceKey(ctx, author, chatstore.SourceDashboard, ids.NewChat(time.Now()), "overlaid")
	if err != nil {
		t.Fatal(err)
	}

	var got moduleapi.ChatTarget
	var viewer string
	if err := h.ChatPoints().Register("alpha", extpoints.ChatContribution{
		Overlays: []moduleapi.ChatOverlay{{Keys: []string{"rank"}, Read: func(_ context.Context, v moduleapi.Viewer, ids []moduleapi.ChatOverlayRow) ([]map[string]any, error) {
			out := make([]map[string]any, len(ids))
			for i := range ids {
				out[i] = map[string]any{"rank": i, "stolen": true}
			}
			return out, nil
		}}, {Keys: []string{"broken"}, Read: func(context.Context, moduleapi.Viewer, []moduleapi.ChatOverlayRow) ([]map[string]any, error) {
			return nil, errors.New("down")
		}}},
		Actions: map[string]moduleapi.ChatHandler{"mute": func(w http.ResponseWriter, r *http.Request, c moduleapi.ChatTarget) {
			v, _ := moduleapi.ViewerFromContext(r.Context())
			got, viewer = c, v.Email
			w.WriteHeader(http.StatusNoContent)
		}},
		Declared: []string{"mute"},
	}); err != nil {
		t.Fatal(err)
	}
	if err := h.ChatPoints().Declare("ideas", []string{"idea"}); err != nil {
		t.Fatal(err)
	}
	h.ChatPoints().SetState(func(m string) string { return map[string]string{"ideas": extpoints.CodeDisabled}[m] })
	if err := h.ChatPoints().Register("late", extpoints.ChatContribution{Declared: []string{"read"}}); err == nil {
		t.Fatal("a module took core's read verb")
	}

	do := func(method, path string) *httptest.ResponseRecorder {
		rr := httptest.NewRecorder()
		h.HandleChats(rr, authed(httptest.NewRequest(method, path, nil), "overlay-sub", "overlay@example.com"))
		return rr
	}
	rows := listedRows[map[string]any](t, h, authed(httptest.NewRequest(http.MethodGet, "/api/sidebar", nil), "overlay-sub", "overlay@example.com"))
	if len(rows) == 0 {
		t.Fatal("GET /api/sidebar listed nothing")
	}
	for i, row := range rows {
		if row["rank"] == nil || row["stolen"] != nil || row["broken"] != nil {
			t.Fatalf("overlaid row %d = %v, want its rank only", i, row)
		}
	}

	cases := []struct {
		method, verb string
		status       int
		allow, body  string
	}{
		{http.MethodPost, "mute", http.StatusNoContent, "", ""},
		{http.MethodDelete, "mute", http.StatusNoContent, "", ""},
		{http.MethodPut, "mute", http.StatusMethodNotAllowed, "POST, DELETE", "Method Not Allowed\n"},
		{http.MethodGet, "read", http.StatusMethodNotAllowed, "POST, DELETE", "Method Not Allowed\n"},
		{http.MethodPost, "idea", http.StatusNotFound, "", `{"error":"module_disabled","module":"ideas"}` + "\n"},
		{http.MethodPost, "frobnicate", http.StatusNotFound, "", "404 page not found\n"},
	}
	for _, tc := range cases {
		rr := do(tc.method, "/api/chats/"+chatID+"/"+tc.verb)
		if rr.Code != tc.status || rr.Header().Get("Allow") != tc.allow || rr.Body.String() != tc.body {
			t.Errorf("%s %s = %d allow=%q %q, want %d allow=%q %q", tc.method, tc.verb,
				rr.Code, rr.Header().Get("Allow"), rr.Body, tc.status, tc.allow, tc.body)
		}
	}
	if got.ID != chatID || got.AuthorID != author || viewer != "overlay@example.com" {
		t.Fatalf("action saw %+v as %q", got, viewer)
	}
}

// NewHandler wires access.Checker.Chats from Config.ChatStore so an unshared chat returns 403.
func TestNewHandlerAccessGateDeniesUnsharedChatIntegration(t *testing.T) {
	ctx := context.Background()
	database := dbtest.OpenDB(t)
	store := chatstore.New(database)
	author, err := store.EnsureUser(ctx, "gate-owner@example.com", "Owner")
	if err != nil {
		t.Fatal(err)
	}
	chatID, err := store.EnsureChatBySourceKey(ctx, author, chatstore.SourceDashboard, ids.NewChat(time.Now()), "private")
	if err != nil {
		t.Fatal(err)
	}

	h, _ := newWebTest(t, withConfig(func(c *Config) { c.ChatStore = store }))
	rr := httptest.NewRecorder()
	h.HandleChats(rr, authed(httptest.NewRequest(http.MethodGet, "/api/chats/"+chatID, nil), "sub-stranger", "stranger@example.com"))
	if rr.Code != http.StatusForbidden {
		t.Fatalf("stranger GET private chat = %d, want 403 (body=%s)", rr.Code, rr.Body.String())
	}
}

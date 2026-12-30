package web

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/RapidataAI/poseidon-core/gateway/internal/chatstore"
	"github.com/RapidataAI/poseidon-core/gateway/internal/db/dbtest"
	"github.com/RapidataAI/poseidon-core/gateway/internal/productitems"
)

// A vessel whose spawn keeps failing has no CR: only its owner reads why.
func TestAVesselThatNeverStartedSaysWhyIntegration(t *testing.T) {
	database := dbtest.OpenDB(t)
	const owner, name = "nostart-owner@example.com", "ves-nostart"
	h := newTestHandler(t)
	chats := chatstore.New(database)
	withChatStore(h, chats)
	h.items = productitems.New(database)
	if _, err := chats.EnsureUser(t.Context(), owner, "Owner"); err != nil {
		t.Fatal(err)
	}
	if _, err := database.Pool.Exec(t.Context(), `INSERT INTO vessels (name, owner_id, spawn_spec, spawn_attempts, spawn_error)
		VALUES ($1, $2, '{}', 8, 'exceeded quota')`, name, testUserID(owner)); err != nil {
		t.Fatal(err)
	}
	for email, told := range map[string]bool{owner: true, "nostart-other@example.com": false} {
		rr := httptest.NewRecorder()
		h.HandleSessions(rr, authed(httptest.NewRequest(http.MethodGet, "/api/sessions/"+name, nil), "sub", email))
		if got := strings.Contains(rr.Body.String(), "exceeded quota"); got != told || told && rr.Code != http.StatusNotFound {
			t.Errorf("%s reads %d %s, want the reason: %v", email, rr.Code, rr.Body, told)
		}
	}
}

package web

import (
	"net/http"
	"net/http/httptest"
	"testing"

	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"
	"github.com/RapidataAI/poseidon-core/gateway/internal/chatstore"
	"github.com/RapidataAI/poseidon-core/gateway/internal/db/dbtest"
	"github.com/RapidataAI/poseidon-core/gateway/internal/extpoints"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
)

// TestUngatedActionSeesWhetherTheCallerWritesIntegration: an ungated module action runs for
// anyone signed in, and CanWriteVessel tells the owner from someone with no grant.
func TestUngatedActionSeesWhetherTheCallerWritesIntegration(t *testing.T) {
	database := dbtest.OpenDB(t)
	const owner, name = "ungated-owner@example.com", "ves-ungatedhost"
	v := cliVessel(name, poseidonv1alpha1.VesselPhaseRunning)
	v.Spec.OwnerID, v.Spec.OwnerEmail = testUserID(owner), owner
	h := newChatHandler(t, true, v)
	withChatStore(h, chatstore.New(database))
	var wrote []bool
	if err := h.SessionPoints().Register("probe", extpoints.Contribution{Declared: []string{"ask-clear"},
		Actions: map[string]moduleapi.SessionAction{"ask-clear": func(w http.ResponseWriter, r *http.Request, _ string) {
			wrote = append(wrote, moduleapi.CanWriteVessel(r.Context()))
			w.WriteHeader(http.StatusNoContent)
		}},
		Ungated: map[string]bool{"ask-clear": true}}); err != nil {
		t.Fatal(err)
	}
	for _, email := range []string{owner, "ungated-other@example.com"} {
		rr := httptest.NewRecorder()
		h.HandleSessions(rr, authed(httptest.NewRequest(http.MethodPost, "/api/sessions/"+name+"/ask-clear", nil), "sub", email))
		if rr.Code != http.StatusNoContent {
			t.Fatalf("%s: %d %s, want the action's 204", email, rr.Code, rr.Body)
		}
	}
	if len(wrote) != 2 || !wrote[0] || wrote[1] {
		t.Fatalf("CanWriteVessel = %v, want [true false] for the owner then a stranger", wrote)
	}
}

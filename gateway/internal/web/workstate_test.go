package web

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"
	"github.com/RapidataAI/poseidon-core/gateway/internal/authz"
	"github.com/RapidataAI/poseidon-core/gateway/internal/authz/authztest"
	"github.com/RapidataAI/poseidon-core/gateway/internal/db/dbtest"
	"github.com/RapidataAI/poseidon-core/gateway/internal/productitems"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
)

func vesselWithState(name string, ws moduleapi.WorkState) *poseidonv1alpha1.Vessel {
	// Work-state lives in Postgres now, not on the CR; the CR carries only the
	// runtime spec/status. The DB-backed tests seed the work-state through the
	// store (see openWebStore / mirrorWeb).
	_ = ws
	return &poseidonv1alpha1.Vessel{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "poseidon"},
		Spec:       poseidonv1alpha1.VesselSpec{OwnerID: testUserID(name + "@example.com"), OwnerEmail: name + "@example.com", OwnerName: "WS Tester"},
		Status:     poseidonv1alpha1.VesselStatus{Phase: poseidonv1alpha1.VesselPhaseRunning},
	}
}

// newWorkStateHandler builds a handler whose fake client treats status as a
// subresource. Work-state, priority and proposals are now Postgres-owned, so the
// persistence tests use newWorkStateHandlerDB; this no-DB variant still covers
// the validation paths (unknown state, not-found, method) that return before any
// store write.
func newWorkStateHandler(t *testing.T, vessels ...*poseidonv1alpha1.Vessel) *Handler {
	t.Helper()
	h, _ := newWebTest(t, withVesselStatus(), withVessels(vessels...))
	return h
}

// openWebStore opens the test Postgres for the web package, skipping cleanly when
// POSEIDON_TEST_DATABASE_URL is unset.
func openWebStore(t *testing.T) *productitems.Store {
	t.Helper()
	database := dbtest.OpenDB(t)
	return productitems.New(database)
}

// newWorkStateHandlerDB is newWorkStateHandler plus a real product-item store
// wired in (h.SetItems), for the persistence round-trips.
func newWorkStateHandlerDB(t *testing.T, vessels ...*poseidonv1alpha1.Vessel) (*Handler, *productitems.Store) {
	t.Helper()
	store := openWebStore(t)
	h := newWorkStateHandler(t, vessels...)
	h.items = store
	return h, store
}

// mirrorWeb mirrors a vessel into the store under its owner so it has a backing
// product item for work-state/priority writes.
func mirrorWeb(t *testing.T, store *productitems.Store, v *poseidonv1alpha1.Vessel) {
	t.Helper()
	if _, err := store.Track(context.Background(), productitems.TrackInput{
		VesselName: v.Name, Owner: moduleapi.Person{ID: testUserID(v.Spec.OwnerEmail), Email: v.Spec.OwnerEmail, Name: v.Spec.OwnerName},
	}); err != nil {
		t.Fatalf("mirror %s: %v", v.Name, err)
	}
}

func postWorkState(t *testing.T, h *Handler, name, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := signedRequest(http.MethodPost, "/api/sessions/"+name+"/workstate", strings.NewReader(body))
	rr := httptest.NewRecorder()
	h.HandleSessions(rr, req)
	return rr
}

func TestSetWorkStateOverridesColumn(t *testing.T) {
	name := "session-ws-override"
	v := vesselWithState(name, moduleapi.WorkBuilding)
	h, store := newWorkStateHandlerDB(t, v)
	mirrorWeb(t, store, v)

	rr := postWorkState(t, h, name, `{"workState":"review"}`)
	if rr.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rr.Code, rr.Body.String())
	}

	var resp sessionResponse
	if err := json.NewDecoder(rr.Body).Decode(&resp); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if resp.WorkState != "review" {
		t.Fatalf("response workState = %q, want review", resp.WorkState)
	}

	// The change must be persisted in Postgres (the source of truth), not just
	// echoed back.
	ws, err := store.WorkStateByVessel(context.Background(), name)
	if err != nil {
		t.Fatalf("read work-state: %v", err)
	}
	if ws != string(moduleapi.WorkReview) {
		t.Fatalf("persisted workState = %q, want review", ws)
	}
}

// A name with neither a live Vessel CR nor a durable work record is unknown and 404s.
func TestSetWorkStateNotFoundIntegration(t *testing.T) {
	h, _ := newWorkStateHandlerDB(t)

	if rr := postWorkState(t, h, "ghost", `{"workState":"done"}`); rr.Code != http.StatusNotFound {
		t.Fatalf("expected 404 for unknown session, got %d", rr.Code)
	}
}

// A chat's Vessel CR is deleted by retention 7 days after its last activity,
// but its durable work record lives on in Postgres — so the chat still shows in
// the sidebar's Active section and must stay completable. Marking it done must
// update the record (200) rather than 404 on the missing CR.
func TestSetWorkStateReapedVesselStillCompletable(t *testing.T) {
	name := "session-reaped"
	// Store-only: mirror a work record, but never register a Vessel CR (the fake
	// client has no objects), reproducing the post-retention shape.
	h, store := newWorkStateHandlerDB(t)
	if _, err := store.Track(context.Background(), productitems.TrackInput{
		VesselName: name, Owner: moduleapi.Person{ID: testUserID("riley@example.com"), Email: "riley@example.com", Name: "WS Tester"},
	}); err != nil {
		t.Fatalf("mirror: %v", err)
	}

	rr := postWorkState(t, h, name, `{"workState":"done"}`)
	if rr.Code != http.StatusOK {
		t.Fatalf("expected 200 for reaped-but-mirrored vessel, got %d: %s", rr.Code, rr.Body.String())
	}

	var resp sessionResponse
	if err := json.NewDecoder(rr.Body).Decode(&resp); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if resp.WorkState != string(moduleapi.WorkDone) {
		t.Fatalf("response workState = %q, want done", resp.WorkState)
	}

	ws, err := store.WorkStateByVessel(context.Background(), name)
	if err != nil {
		t.Fatalf("read work-state: %v", err)
	}
	if ws != string(moduleapi.WorkDone) {
		t.Fatalf("persisted workState = %q, want done", ws)
	}
}

// A manual set is a person's board move: the change hooks see it as derived, which rolls the
// tree up without waking a session, whether the vessel is live or reaped.
func TestSetWorkStateNotifiesADerivedChange(t *testing.T) {
	live := vesselWithState("session-ws-rollup", moduleapi.WorkBuilding)
	h, store := newWorkStateHandlerDB(t, live)
	mirrorWeb(t, store, live)
	const reaped = "session-ws-rollup-reaped"
	if _, err := store.Track(context.Background(), productitems.TrackInput{
		VesselName: reaped, Owner: moduleapi.Person{ID: testUserID("riley@example.com"), Email: "riley@example.com", Name: "WS Tester"},
	}); err != nil {
		t.Fatalf("mirror: %v", err)
	}
	var seen []moduleapi.WorkChange
	store.WorkHooks().AddChangeHook("splits", func(_ context.Context, c moduleapi.WorkChange) { seen = append(seen, c) })

	for _, name := range []string{live.Name, reaped} {
		if rr := postWorkState(t, h, name, `{"workState":"done"}`); rr.Code != http.StatusOK {
			t.Fatalf("%s: expected 200, got %d: %s", name, rr.Code, rr.Body.String())
		}
	}
	want := []moduleapi.WorkChange{
		{Vessel: live.Name, From: "building", To: "done", Derived: true},
		{Vessel: reaped, From: "building", To: "done", Derived: true},
	}
	if !reflect.DeepEqual(seen, want) {
		t.Fatalf("changes = %+v, want %+v", seen, want)
	}
}

// An unknown state, awaiting-approval (derived from a pending proposal, never set), a GET,
// a viewer role, and a non-owner targeting an untracked private vessel are all refused.
func TestSetWorkStateRefusals(t *testing.T) {
	v := vesselWithState("session-ws-refusals", moduleapi.WorkBuilding)
	h, store := newWorkStateHandlerDB(t, v)
	viewerEmail := "ws-viewer@example.com"
	memberEmail := "ws-member@example.com"
	people := authztest.New(h.chatStore, harnessAdmin)
	people.SetRoles(viewerEmail, authz.RoleViewer)
	policy := people.Service()
	h.authzPolicy = &policy
	for _, tc := range []struct {
		name, method, body, asEmail string
		want                        int
	}{
		{"unknown state", http.MethodPost, `{"workState":"shipped"}`, "", http.StatusBadRequest},
		{"derived state", http.MethodPost, `{"workState":"awaiting-approval"}`, "", http.StatusBadRequest},
		{"get method", http.MethodGet, "", "", http.StatusMethodNotAllowed},
		{"viewer role", http.MethodPost, `{"workState":"done"}`, viewerEmail, http.StatusForbidden},
		{"untracked private vessel", http.MethodPost, `{"workState":"done"}`, memberEmail, http.StatusForbidden},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := signedRequest(tc.method, "/api/sessions/session-ws-refusals/workstate", strings.NewReader(tc.body))
			if tc.asEmail != "" {
				req = authed(httptest.NewRequest(tc.method, "/api/sessions/session-ws-refusals/workstate",
					strings.NewReader(tc.body)), "auth0|"+tc.asEmail, tc.asEmail)
			}
			rr := httptest.NewRecorder()
			h.HandleSessions(rr, req)
			if rr.Code != tc.want {
				t.Errorf("%s %s = %d, want %d: %s", tc.method, tc.body, rr.Code, tc.want, rr.Body.String())
			}
		})
	}
	if ws, err := store.WorkStateByVessel(t.Context(), "session-ws-refusals"); err != nil || ws != "" {
		t.Errorf("untracked vessel must stay untracked after refusals: ws=%q err=%v", ws, err)
	}
}

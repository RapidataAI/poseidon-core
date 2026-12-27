package web

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"
	"github.com/RapidataAI/poseidon-core/gateway/internal/inbox"
)

// TestInboxEndpoint drives GET /api/inbox over a fake cluster: the owner's Failed vessel is blocked.
func TestInboxEndpoint(t *testing.T) {
	const owner = "inbox-riley@example.com"

	// A Failed vessel owned by the viewer → blocked bucket.
	failed := mkVessel("session-inbox-failed", time.Now())
	failed.Spec.OwnerID, failed.Spec.OwnerEmail = testUserID(owner), owner
	failed.Status.Phase = poseidonv1alpha1.VesselPhaseFailed
	h := newTestHandler(t, failed)
	resp := doInboxRequestAs(t, h, "inbox-sub", owner)

	if resp.Owner != testUserID(owner) {
		t.Fatalf("owner echo: want %q, got %q", owner, resp.Owner)
	}
	if !hasVessel(resp.Buckets.Blocked, "session-inbox-failed") {
		t.Fatalf("blocked bucket missing failed vessel: %+v", resp.Buckets.Blocked)
	}

	// Owner-switch: a different viewer sees none of these.
	other := doInboxRequestAs(t, h, "other-sub", "nobody@example.com")
	if len(other.Buckets.Blocked) != 0 {
		t.Fatalf("owner-switch leaked items: %+v", other.Buckets)
	}

	// Another person's inbox is an admin's to read only.
	for viewer, want := range map[string]int{"nobody@example.com": http.StatusForbidden, harnessAdmin: http.StatusOK} {
		rr := httptest.NewRecorder()
		h.HandleInbox(rr, authed(httptest.NewRequest(http.MethodGet, "/api/inbox?owner="+owner, nil), "sub", viewer))
		if rr.Code != want {
			t.Errorf("%s reading %s's inbox = %d, want %d", viewer, owner, rr.Code, want)
		}
	}
}

func doInboxRequestAs(t *testing.T, h *Handler, sub, email string) inbox.Response {
	t.Helper()
	req := authed(httptest.NewRequest(http.MethodGet, "/api/inbox", nil), sub, email)
	rr := httptest.NewRecorder()
	h.HandleInbox(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("inbox status: %d", rr.Code)
	}
	var body inbox.Response
	if err := json.NewDecoder(rr.Body).Decode(&body); err != nil {
		t.Fatalf("decode inbox body: %v", err)
	}
	return body
}

func hasVessel(items []inbox.Item, vessel string) bool {
	for _, it := range items {
		if it.Vessel == vessel {
			return true
		}
	}
	return false
}

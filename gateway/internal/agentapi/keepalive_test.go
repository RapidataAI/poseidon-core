package agentapi

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"
	"github.com/RapidataAI/poseidon-core/pkg/sharedpolicy"
	"github.com/RapidataAI/poseidon-core/pkg/vesselspec"
)

func vesOwned(name, owner string, phase poseidonv1alpha1.VesselPhase) *poseidonv1alpha1.Vessel {
	return &poseidonv1alpha1.Vessel{
		ObjectMeta: metav1.ObjectMeta{
			Name:      name,
			Namespace: "poseidon",
		},
		Spec:   poseidonv1alpha1.VesselSpec{OwnerID: owner},
		Status: poseidonv1alpha1.VesselStatus{Phase: phase},
	}
}

// lastActivity reads back a vessel's Status.LastActivityTime from the fake
// client, returning nil if the vessel was never touched.
func lastActivity(t *testing.T, c client.Client, name string) *metav1.Time {
	t.Helper()
	var v poseidonv1alpha1.Vessel
	if err := c.Get(context.Background(), client.ObjectKey{Namespace: "poseidon", Name: name}, &v); err != nil {
		t.Fatalf("get %s: %v", name, err)
	}
	return v.Status.LastActivityTime
}

func serveKeepAlive(t *testing.T, h *testHarness, body string) KeepAliveResponse {
	t.Helper()
	return serveKeepAliveWith(t, h, &KeepAliveHandler{Router: h.router}, body)
}

func serveKeepAliveWith(t *testing.T, h *testHarness, handler *KeepAliveHandler, body string) KeepAliveResponse {
	t.Helper()
	mux := h.auth.Middleware(http.HandlerFunc(handler.HandleKeepAlive))

	r := httptest.NewRequest(http.MethodPost, "/agent/keepalive", strings.NewReader(body))
	r.Header.Set("Authorization", "Bearer good-token")
	r.Header.Set(VesselHeader, "cli-riley-self")
	r.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, r)
	if w.Code != http.StatusOK {
		t.Fatalf("keepalive returned %d: %s", w.Code, w.Body.String())
	}
	var resp KeepAliveResponse
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode keepalive response: %v", err)
	}
	return resp
}

func TestKeepAlive_RefreshesCallerOnly(t *testing.T) {
	self := vesOwned("cli-riley-self", "riley", poseidonv1alpha1.VesselPhaseRunning)
	self.Status.AuthTokenSecret = "cli-riley-self-auth"
	sibling := vesOwned("cli-riley-other", "riley", poseidonv1alpha1.VesselPhaseRunning)
	h := newHarness(t, self, sibling, sec("cli-riley-self-auth", "good-token"))

	serveKeepAlive(t, h, `{}`)

	if lastActivity(t, h.client, "cli-riley-self") == nil {
		t.Fatal("expected caller to be refreshed")
	}
	if lastActivity(t, h.client, "cli-riley-other") != nil {
		t.Fatal("sibling refreshed without include_owner_siblings")
	}
}

func TestKeepAlive_RefreshesRunningSiblingsOnly(t *testing.T) {
	self := vesOwned("cli-riley-self", "riley", poseidonv1alpha1.VesselPhaseRunning)
	self.Status.AuthTokenSecret = "cli-riley-self-auth"
	runningSib := vesOwned("cli-riley-running", "riley", poseidonv1alpha1.VesselPhaseRunning)
	sleepingSib := vesOwned("cli-riley-sleeping", "riley", poseidonv1alpha1.VesselPhaseSleeping)
	otherOwner := vesOwned("cli-bob-running", "bob", poseidonv1alpha1.VesselPhaseRunning)

	h := newHarness(t, self, runningSib, sleepingSib, otherOwner, sec("cli-riley-self-auth", "good-token"))

	serveKeepAlive(t, h, `{"include_owner_siblings": true}`)

	if lastActivity(t, h.client, "cli-riley-self") == nil {
		t.Fatal("caller not refreshed")
	}
	if lastActivity(t, h.client, "cli-riley-running") == nil {
		t.Fatal("running same-owner sibling not refreshed")
	}
	if lastActivity(t, h.client, "cli-riley-sleeping") != nil {
		t.Fatal("sleeping sibling was resurrected — keepalive must not wake sleepers")
	}
	if lastActivity(t, h.client, "cli-bob-running") != nil {
		t.Fatal("a different owner's vessel was refreshed — owner scoping breached")
	}
}

func TestKeepAlive_ExplicitVesselsWakeAndScopeByOwner(t *testing.T) {
	self := vesOwned("cli-riley-self", "riley", poseidonv1alpha1.VesselPhaseRunning)
	self.Status.AuthTokenSecret = "cli-riley-self-auth"
	// A named sibling that is asleep — it must be woken (touched) anyway.
	napped := vesOwned("cli-riley-napped", "riley", poseidonv1alpha1.VesselPhaseSleeping)
	// A named vessel owned by someone else — must be refused even if named.
	foreign := vesOwned("cli-bob-named", "bob", poseidonv1alpha1.VesselPhaseRunning)

	h := newHarness(t, self, napped, foreign, sec("cli-riley-self-auth", "good-token"))

	serveKeepAlive(t, h, `{"vessels":["cli-riley-napped","cli-bob-named"]}`)

	if lastActivity(t, h.client, "cli-riley-napped") == nil {
		t.Fatal("named sleeping same-owner sibling was not woken")
	}
	if lastActivity(t, h.client, "cli-bob-named") != nil {
		t.Fatal("named cross-owner vessel was refreshed — owner scoping breached")
	}
}

func TestKeepAlive_AuthorizesByOwnerIDAndSkipsBlocked(t *testing.T) {
	self := vesOwned("cli-riley-self", "u-riley", poseidonv1alpha1.VesselPhaseRunning)
	self.Spec.OwnerEmail = "riley@example.com"
	self.Status.AuthTokenSecret = "cli-riley-self-auth"

	// Reassigned to riley: the same users.id, whatever email it shows.
	reassigned := vesOwned("cli-reassigned-riley", "u-riley", poseidonv1alpha1.VesselPhaseRunning)
	reassigned.Spec.OwnerEmail = "RILEY@example.com"

	// Riley's email on another person's vessel does not make it riley's.
	sameEmail := vesOwned("cli-same-email", "u-impostor", poseidonv1alpha1.VesselPhaseRunning)
	sameEmail.Spec.OwnerEmail = "riley@example.com"

	// Same owner, but blocked awaiting new-owner credential claim.
	blocked := vesOwned("cli-riley-blocked", "u-riley", poseidonv1alpha1.VesselPhaseRunning)
	blocked.Annotations = map[string]string{vesselspec.NeedsOwnerCredentialAnnotation: "true"}

	h := newHarness(t, self, reassigned, sameEmail, blocked, sec("cli-riley-self-auth", "good-token"))
	serveKeepAlive(t, h, `{"include_owner_siblings":true,"vessels":["cli-same-email","cli-riley-blocked"]}`)

	if lastActivity(t, h.client, "cli-reassigned-riley") == nil {
		t.Fatal("a sibling with the caller's owner id was not refreshed")
	}
	if lastActivity(t, h.client, "cli-same-email") != nil {
		t.Fatal("a sibling showing the owner's email under another id was refreshed")
	}
	if lastActivity(t, h.client, "cli-riley-blocked") != nil {
		t.Fatal("reassign-blocked sibling was refreshed")
	}
}

func TestKeepAlive_RestrictsSiblingsForProfiledAndShared(t *testing.T) {
	for _, tc := range []struct {
		name    string
		profile string
		pol     *sharedpolicy.Policy
		wantSib bool
	}{
		{name: "profiled vessel", profile: "memory-dream", pol: sharedpolicy.Private()},
		{name: "shared without other-sessions", pol: sharedpolicy.ForTestShared(sharedpolicy.CapOrgRepoPR)},
		{name: "shared with other-sessions", pol: sharedpolicy.ForTestShared(sharedpolicy.CapOtherSessions), wantSib: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			self := vesOwned("cli-riley-self", "riley", poseidonv1alpha1.VesselPhaseRunning)
			self.Status.AuthTokenSecret = "cli-riley-self-auth"
			self.Spec.Profile = tc.profile
			sib := vesOwned("cli-riley-sib", "riley", poseidonv1alpha1.VesselPhaseRunning)
			named := vesOwned("cli-riley-named", "riley", poseidonv1alpha1.VesselPhaseSleeping)
			h := newHarness(t, self, sib, named, sec("cli-riley-self-auth", "good-token"))
			h.auth.SharedPolicy = func(context.Context, string, string) (*sharedpolicy.Policy, error) { return tc.pol, nil }

			resp := serveKeepAliveWith(t, h, &KeepAliveHandler{Router: h.router},
				`{"include_owner_siblings":true,"vessels":["cli-riley-named"]}`)
			if tc.wantSib {
				if len(resp.Refreshed) != 3 {
					t.Fatalf("refreshed = %v, want 3 vessels", resp.Refreshed)
				}
				return
			}
			if !slices.Equal(resp.Refreshed, []string{"cli-riley-self"}) {
				t.Fatalf("refreshed = %v, want [cli-riley-self]", resp.Refreshed)
			}
			if lastActivity(t, h.client, "cli-riley-sib") != nil || lastActivity(t, h.client, "cli-riley-named") != nil {
				t.Fatal("sibling was refreshed")
			}
		})
	}
}

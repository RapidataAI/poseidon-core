package agentapi

import (
	"bytes"
	"context"
	"flag"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"
	"github.com/RapidataAI/poseidon-core/gateway/internal/db/dbtest"
	"github.com/RapidataAI/poseidon-core/gateway/internal/productitems"
	"github.com/RapidataAI/poseidon-core/gateway/internal/vessel"
	"github.com/RapidataAI/poseidon-core/pkg/chatsession"
	"github.com/RapidataAI/poseidon-core/pkg/k8stest"
	"github.com/RapidataAI/poseidon-core/pkg/sharedpolicy"
	"github.com/RapidataAI/poseidon-core/pkg/vesselspec"
)

var updateGolden = flag.Bool("update", false, "rewrite the testdata golden files")

// assertGolden compares a response's status, content type and exact body bytes with testdata/<file>.
func assertGolden(t *testing.T, w *httptest.ResponseRecorder, file string) {
	t.Helper()
	got := fmt.Appendf(nil, "%d %s\n%s", w.Code, w.Header().Get("Content-Type"), w.Body.Bytes())
	path := filepath.Join("testdata", file)
	if *updateGolden {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, got, 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read golden (go test -update writes it): %v", err)
	}
	if !bytes.Equal(got, want) {
		t.Errorf("%s:\n got %q\nwant %q", file, got, want)
	}
}

// testHarness wires up a fake K8s client + an Authenticator + a Replier in
// dry-run mode. Tests pick what they need.
type testHarness struct {
	client client.Client
	auth   *Authenticator
	router *vessel.Router
	store  *productitems.Store // set only by newHarnessWithDB
}

func newHarness(t *testing.T, objs ...client.Object) *testHarness {
	t.Helper()
	c := k8stest.NewBuilder().
		WithStatusSubresource(&poseidonv1alpha1.Vessel{}).
		WithObjects(objs...).Build()
	return &testHarness{
		client: c,
		auth: &Authenticator{K8s: c, Namespace: "poseidon",
			SharedPolicy: func(context.Context, string, string) (*sharedpolicy.Policy, error) {
				return sharedpolicy.Private(), nil
			}},
		router: &vessel.Router{K8s: c, Namespace: "poseidon"},
	}
}

// newHarnessWithDB is newHarness plus a real product-item store wired onto the
// Router (h.store / h.router.Items). The PR-link and decomposition handlers now
// persist work-state + PRs to Postgres, so a round-trip test needs a live DB;
// it skips cleanly when POSEIDON_TEST_DATABASE_URL is unset.
func newHarnessWithDB(t *testing.T, objs ...client.Object) *testHarness {
	t.Helper()
	database := dbtest.OpenDB(t)
	store := productitems.New(database)
	h := newHarness(t, objs...)
	h.store = store
	h.router.Items = store
	return h
}

// ownChat is every fixture vessel's own chat id.
const ownChat = "cht_own"

func ves(name, secretName string) *poseidonv1alpha1.Vessel {
	return &poseidonv1alpha1.Vessel{
		ObjectMeta: metav1.ObjectMeta{
			Name:      name,
			Namespace: "poseidon",
			Annotations: map[string]string{
				"poseidon.codes/chat-space":  "spaces/ROOM",
				"poseidon.codes/chat-thread": "threads/T",
			},
		},
		Spec: poseidonv1alpha1.VesselSpec{Chat: ownChat},
		Status: poseidonv1alpha1.VesselStatus{
			AuthTokenSecret: secretName,
		},
	}
}

// vesNoChat returns a Vessel without the chat-space / chat-thread
// annotations — the shape produced by the web UI's /api/sessions endpoint
// and the GitHub webhook handler. Used to verify the stakeholder API
// degrades gracefully (cached-DM path still works, room fallback errors
// out clearly) for non-chat-spawned sessions.
func vesNoChat(name, secretName string) *poseidonv1alpha1.Vessel {
	return &poseidonv1alpha1.Vessel{
		ObjectMeta: metav1.ObjectMeta{
			Name:      name,
			Namespace: "poseidon",
		},
		Spec: poseidonv1alpha1.VesselSpec{Chat: ownChat},
		Status: poseidonv1alpha1.VesselStatus{
			AuthTokenSecret: secretName,
		},
	}
}

// vesDashboardDedicated returns a Vessel shaped like a dashboard-created
// dedicated cli chat: it carries the synthetic DashboardChatSpace as its
// chat-space annotation (what web.spawnDedicatedVessel stamps so the operator
// runs the reply-stream tailer) and an owner email, but no per-chat vessel
// annotations. Its transcript pod streams with no session key.
func vesDashboardDedicated(name, secretName, ownerEmail string) *poseidonv1alpha1.Vessel {
	return &poseidonv1alpha1.Vessel{
		ObjectMeta: metav1.ObjectMeta{
			Name:      name,
			Namespace: "poseidon",
			Annotations: map[string]string{
				"poseidon.codes/chat-space": chatsession.DashboardChatSpace,
			},
		},
		Spec:   poseidonv1alpha1.VesselSpec{Chat: ownChat, OwnerID: ownerEmail, OwnerEmail: ownerEmail},
		Status: poseidonv1alpha1.VesselStatus{AuthTokenSecret: secretName},
	}
}

func sec(name string, token string) *corev1.Secret {
	return &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "poseidon"},
		Data:       map[string][]byte{"token": []byte(token)},
	}
}

// A vessel authenticates only with its own AuthTokenSecret: a sibling's token naming it, a bad or
// missing bearer, a missing or unknown vessel header are all refused.
func TestAuth_Authenticate(t *testing.T) {
	h := newHarness(t,
		ves("t-abc", "t-abc-auth"), sec("t-abc-auth", "good-token"),
		ves("t-beta", "t-beta-auth"), sec("t-beta-auth", "beta-token"),
	)
	cases := []struct {
		name string
		mod  func(r *http.Request)
		ok   bool
	}{
		{"own token", func(*http.Request) {}, true},
		{"wrong token", func(r *http.Request) { r.Header.Set("Authorization", "Bearer wrong-token") }, false},
		{"another vessel's token", func(r *http.Request) { r.Header.Set("Authorization", "Bearer beta-token") }, false},
		{"no auth header", func(r *http.Request) { r.Header.Del("Authorization") }, false},
		{"wrong prefix", func(r *http.Request) { r.Header.Set("Authorization", "Basic xyz") }, false},
		{"no vessel header", func(r *http.Request) { r.Header.Del(VesselHeader) }, false},
		{"unknown vessel", func(r *http.Request) { r.Header.Set(VesselHeader, "t-nope") }, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := httptest.NewRequest(http.MethodPost, "/agent/x", nil)
			r.Header.Set("Authorization", "Bearer good-token")
			r.Header.Set(VesselHeader, "t-abc")
			tc.mod(r)
			got, err := h.auth.authenticate(r)
			if tc.ok != (err == nil) || (tc.ok && got.Name != "t-abc") {
				t.Fatalf("authenticate = %v, %v; want ok=%v for t-abc", got, err, tc.ok)
			}
		})
	}
}

func TestAuthRejectsReassignBlockedVessel(t *testing.T) {
	started := metav1.NewTime(time.Now().Add(-time.Minute).UTC().Truncate(time.Second))
	needsOwner := ves("t-reassigned", "t-reassigned-auth")
	needsOwner.Annotations[vesselspec.NeedsOwnerCredentialAnnotation] = "true"

	stale := ves("t-stale", "t-stale-auth")
	stale.Status.Phase = poseidonv1alpha1.VesselPhaseRunning
	stale.Status.StartTime = &started
	stale.Annotations[vesselspec.CredentialChangedAtAnnotation] = vesselspec.CredentialChangedAtValue(time.Now(), &started)

	h := newHarness(t,
		needsOwner, sec("t-reassigned-auth", "tok-1"),
		stale, sec("t-stale-auth", "tok-2"),
	)
	for _, tc := range []struct{ name, tok string }{
		{"t-reassigned", "tok-1"},
		{"t-stale", "tok-2"},
	} {
		r := httptest.NewRequest(http.MethodPost, "/agent/memory", nil)
		r.Header.Set("Authorization", "Bearer "+tc.tok)
		r.Header.Set(VesselHeader, tc.name)
		if got, err := h.auth.authenticate(r); err == nil || got != nil {
			t.Fatalf("%s: authenticate = (%v, %v), want error", tc.name, got, err)
		}
	}
}

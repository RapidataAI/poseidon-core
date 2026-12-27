package prlink

import (
	"context"
	"strings"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"
	"github.com/RapidataAI/poseidon-core/gateway/internal/chatstore"
	"github.com/RapidataAI/poseidon-core/gateway/internal/db/dbtest"
	"github.com/RapidataAI/poseidon-core/gateway/internal/productitems"
	"github.com/RapidataAI/poseidon-core/gateway/internal/vessel"
	"github.com/RapidataAI/poseidon-core/pkg/k8stest"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
)

// testHarness is a fake Kubernetes client behind a Router, plus the product-item store
// the PR sets live in when newHarnessWithDB opened one.
type testHarness struct {
	client client.Client
	router *vessel.Router
	store  *productitems.Store
	chats  *chatstore.Store
}

func newHarness(t *testing.T, objs ...client.Object) *testHarness {
	t.Helper()
	c := k8stest.NewBuilder().
		WithStatusSubresource(&poseidonv1alpha1.Vessel{}).
		WithObjects(objs...).Build()
	return &testHarness{client: c, router: &vessel.Router{K8s: c, Namespace: "poseidon"}}
}

// newHarnessWithDB skips without POSEIDON_TEST_DATABASE_URL: PR sets and work-state live
// in Postgres.
func newHarnessWithDB(t *testing.T, objs ...client.Object) *testHarness {
	t.Helper()
	database := dbtest.OpenDB(t)
	store := productitems.New(database)
	h := newHarness(t, objs...)
	h.store = store
	h.chats = chatstore.New(database)
	h.router.Items = store
	return h
}

// uniqueVesselName keeps tests sharing one database from colliding on a vessel's item.
func uniqueVesselName(t *testing.T) string {
	t.Helper()
	s := strings.ToLower(t.Name())
	s = strings.NewReplacer("/", "-", "_", "-").Replace(s)
	return "cli-" + s
}

func vesNoChat(name string) *poseidonv1alpha1.Vessel {
	return &poseidonv1alpha1.Vessel{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "poseidon"}}
}

// vesWork has an owner's email; setupPR gives it the users.id MirrorVessel needs.
func vesWork(name string) *poseidonv1alpha1.Vessel {
	v := vesNoChat(name)
	v.Spec.OwnerEmail = name + "@example.com"
	v.Spec.OwnerName = "PR Tester"
	return v
}

// setupPR mints a mirrored vessel with the seed work-state and PRs (none when nil).
func setupPR(t *testing.T, ws moduleapi.WorkState, prs []productitems.PR) (*testHarness, string) {
	t.Helper()
	name := uniqueVesselName(t)
	v := vesWork(name)
	h := newHarnessWithDB(t)
	id, err := h.chats.EnsureUser(context.Background(), v.Spec.OwnerEmail, v.Spec.OwnerName)
	if err != nil {
		t.Fatal(err)
	}
	v.Spec.OwnerID = id
	if err := h.router.K8s.Create(context.Background(), v); err != nil {
		t.Fatal(err)
	}
	if _, err := h.store.Track(context.Background(), productitems.TrackInput{
		VesselName: name, Owner: moduleapi.Person{ID: id, Email: v.Spec.OwnerEmail, Name: v.Spec.OwnerName},
	}); err != nil {
		t.Fatalf("mirror %s: %v", name, err)
	}
	if prs == nil {
		prs = []productitems.PR{}
	}
	seedPRs(t, h, name, ws, prs)
	return h, name
}

func seedPRs(t *testing.T, h *testHarness, name string, ws moduleapi.WorkState, prs []productitems.PR) {
	t.Helper()
	if err := h.store.SetPRsByVessel(context.Background(), name, prs); err != nil {
		t.Fatalf("seed PRs %s: %v", name, err)
	}
	h.router.SetWorkState(context.Background(), name, ws)
}

// readStatus returns a vessel's work-state and its first PR.
func readStatus(t *testing.T, h *testHarness, name string) (moduleapi.WorkState, *productitems.PR) {
	t.Helper()
	ws, err := h.store.WorkStateByVessel(context.Background(), name)
	if err != nil {
		t.Fatalf("work-state %s: %v", name, err)
	}
	prs := readPRs(t, h, name)
	if len(prs) == 0 {
		return moduleapi.WorkState(ws), nil
	}
	return moduleapi.WorkState(ws), &prs[0]
}

func readPRs(t *testing.T, h *testHarness, name string) []productitems.PR {
	t.Helper()
	prs, err := h.store.PRsByVessel(context.Background(), name)
	if err != nil {
		t.Fatalf("read PRs %s: %v", name, err)
	}
	return prs
}

type delivery struct {
	vessel  string
	session string
	prompt  string
}

type recordingDeliverer struct {
	calls      int
	vessel     string
	session    string
	prompt     string
	deliveries []delivery
}

func (d *recordingDeliverer) DeliverToVessel(_ context.Context, vesselName, sessionKey, prompt string) error {
	d.calls++
	d.vessel = vesselName
	d.session = sessionKey
	d.prompt = prompt
	d.deliveries = append(d.deliveries, delivery{vessel: vesselName, session: sessionKey, prompt: prompt})
	return nil
}

// noChat is the ChatKey of a vessel no chat started (CLI or GitHub spawned).
func noChat(*poseidonv1alpha1.Vessel, string) (string, string, bool) { return "", "", false }

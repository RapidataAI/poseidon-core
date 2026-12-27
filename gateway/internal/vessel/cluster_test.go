package vessel

import (
	"context"
	"errors"
	"io"
	"testing"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"

	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"
	"github.com/RapidataAI/poseidon-core/gateway/internal/agents/agentstest"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
)

// A vessel retention reaped is not found, not an error: modules asking about one (Renovate
// triage's last session) read it as not running.
func TestClusterVesselReportsAGoneVesselAsNotFound(t *testing.T) {
	live := newVessel("session-live")
	live.Spec.OwnerID = "u-a"
	c := Cluster{Router: newTestRouter(t, live)}

	info, ok, err := c.Vessel(context.Background(), "session-live")
	if err != nil || !ok || info.Name != "session-live" || info.OwnerID != "u-a" {
		t.Fatalf("live vessel = %+v, %v, %v", info, ok, err)
	}
	if info, ok, err := c.Vessel(context.Background(), "session-gone"); err != nil || ok || info.Name != "" {
		t.Fatalf("gone vessel = %+v, %v, %v; want not found and no error", info, ok, err)
	}
}

// A module reads a vessel's feature tree from the CR until a lineage source runs: a tree
// member names its root, a root names itself.
func TestInfoOfNamesTheFeatureTree(t *testing.T) {
	root := &poseidonv1alpha1.Vessel{ObjectMeta: metav1.ObjectMeta{Name: "node-root"}}
	child := &poseidonv1alpha1.Vessel{ObjectMeta: metav1.ObjectMeta{Name: "node-child"},
		Spec: poseidonv1alpha1.VesselSpec{ParentRef: "node-root", FeatureRef: "node-root"}}
	if got := InfoOf(root); got.Feature != "node-root" || got.Parent != "" {
		t.Errorf("root = feature %q, parent %q", got.Feature, got.Parent)
	}
	if got := InfoOf(child); got.Feature != "node-root" || got.Parent != "node-root" {
		t.Errorf("child = feature %q, parent %q", got.Feature, got.Parent)
	}
}

// A module tails pod logs in the sessions namespace only, and learns when there is no reader.
func TestClusterPodLogsStayInTheSessionsNamespace(t *testing.T) {
	ctx := context.Background()
	opts := moduleapi.PodLogOptions{Container: "composer", TailLines: 200}
	none := Cluster{Router: &Router{DefaultHarness: agentstest.Harness, Namespace: "sessions"}}
	if _, err := none.PodLogs(ctx, "sessions", "env-a", opts); !errors.Is(err, moduleapi.ErrNoPodLogs) {
		t.Fatalf("no reader: err = %v, want ErrNoPodLogs", err)
	}
	c := Cluster{Router: &Router{DefaultHarness: agentstest.Harness, Namespace: "sessions"}, ControlPlane: "poseidon", Logs: fake.NewClientset()}
	for _, ns := range []string{"sessions"} {
		stream, err := c.PodLogs(ctx, ns, "env-a", opts)
		if err != nil {
			t.Fatalf("%s: %v", ns, err)
		}
		b, _ := io.ReadAll(stream)
		_ = stream.Close()
		if string(b) != "fake logs" {
			t.Fatalf("%s: read %q", ns, b)
		}
	}
	for _, ns := range []string{"poseidon", "old", "kube-system", ""} {
		if _, err := c.PodLogs(ctx, ns, "gateway-0", opts); !apierrors.IsForbidden(err) {
			t.Errorf("namespace %q: err = %v, want Forbidden", ns, err)
		}
	}
}

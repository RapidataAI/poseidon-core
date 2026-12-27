package servertest

import (
	"context"
	"strings"
	"testing"
	"time"

	k8sruntime "k8s.io/apimachinery/pkg/runtime"
	utilruntime "k8s.io/apimachinery/pkg/util/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"
	"github.com/RapidataAI/poseidon-core/gateway/internal/agentapi"
	"github.com/RapidataAI/poseidon-core/gateway/internal/prlink"
	"github.com/RapidataAI/poseidon-core/gateway/internal/productitems"
	"github.com/RapidataAI/poseidon-core/gateway/internal/vessel"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
	"github.com/RapidataAI/poseidon-core/pkg/vcsbus"
)

// Wakes records whom core's version-control reactions woke, as "<vessel>/<session>: <first line>".
type Wakes struct {
	got chan string
}

// DeliverToVessel implements prlink.Deliverer.
func (w *Wakes) DeliverToVessel(_ context.Context, vesselName, sessionKey, prompt string) error {
	w.got <- vesselName + "/" + sessionKey + ": " + strings.SplitN(prompt, "\n", 2)[0]
	return nil
}

// Next waits up to five seconds for the next wake and returns it.
func (w *Wakes) Next(t testing.TB) string {
	t.Helper()
	select {
	case line := <-w.got:
		return line
	case <-time.After(5 * time.Second):
		t.Fatal("no wake within 5s")
		return ""
	}
}

// TrackVCS seeds a fake-cluster vessel with one open PR on core's DB, recorded under provider as
// core records a PR it links, and wires core's VCS subscribers with a wake recorder; the provider
// module publishing on the bus drives them, and only its events match the PR.
func (c *Core) TrackVCS(t testing.TB, provider, name, owner, repo string, number int, branch, session string,
) (*vcsbus.Bus, *Wakes) {
	t.Helper()
	ctx := context.Background()
	v := &poseidonv1alpha1.Vessel{}
	v.Name, v.Namespace = name, "poseidon"
	ownerID, err := c.chats.EnsureUser(ctx, owner, owner)
	if err != nil {
		t.Fatal(err)
	}
	v.Spec.OwnerID, v.Spec.OwnerEmail = ownerID, owner
	scheme := k8sruntime.NewScheme()
	utilruntime.Must(poseidonv1alpha1.AddToScheme(scheme))
	k8s := fake.NewClientBuilder().WithScheme(scheme).
		WithStatusSubresource(&poseidonv1alpha1.Vessel{}).WithObjects(v).Build()
	items := productitems.New(c.db)
	in := productitems.TrackInput{VesselName: name, Owner: moduleapi.Person{ID: ownerID, Email: owner}}
	if _, err := items.Track(ctx, in); err != nil {
		t.Fatal(err)
	}
	if err := items.SetPRsByVessel(ctx, name, []productitems.PR{
		{Provider: provider, Repo: repo, Number: number, Branch: branch, State: "open", SessionKey: session},
	}); err != nil {
		t.Fatal(err)
	}
	bus, wakes := vcsbus.New(), &Wakes{got: make(chan string, 16)}
	prlink.SubscribeCore(prlink.Core{Bus: bus, Router: &vessel.Router{K8s: k8s, Namespace: "poseidon", Items: items},
		Stream: wakes, ChatStore: c.chats, ChatKey: agentapi.ChatSourceKey})
	return bus, wakes
}

// WorkState returns name's work-state from core's productitems store.
func (c *Core) WorkState(t testing.TB, name string) string {
	t.Helper()
	ws, err := productitems.New(c.db).WorkStateByVessel(context.Background(), name)
	if err != nil {
		t.Fatal(err)
	}
	return ws
}

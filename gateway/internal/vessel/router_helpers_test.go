package vessel

import (
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"
	"github.com/RapidataAI/poseidon-core/gateway/internal/agents"
	"github.com/RapidataAI/poseidon-core/gateway/internal/agents/agentstest"
	"github.com/RapidataAI/poseidon-core/gateway/internal/usercreds"
	"github.com/RapidataAI/poseidon-core/pkg/k8stest"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
)

func newTestRouter(t *testing.T, objs ...client.Object) *Router {
	t.Helper()
	return routerOn(t, k8stest.NewBuilder().WithObjects(objs...).Build())
}

// routerOn is a Router on c whose agents are the pane module, over c's credential store, and relay.
func routerOn(t *testing.T, c client.Client) *Router {
	t.Helper()
	store := usercreds.NewStore(c, "poseidon")
	reg := agents.New()
	agentstest.Declare(t, reg, store)
	agentstest.DeclareRelay(t, reg)
	return &Router{DefaultHarness: agentstest.Harness, K8s: c, Namespace: "poseidon", Creds: store, Agents: reg}
}

// give stores the pane token of userID on r's credential store, returning its Secret's name.
func give(t *testing.T, r *Router, userID string) string {
	t.Helper()
	return agentstest.Give(t, r.Creds.(*usercreds.Store), userID)
}

// person is a test owner whose users.id is derived from email, for a router without a database.
func person(email string) moduleapi.Person {
	return moduleapi.Person{ID: "id-" + email, Email: email, Name: email}
}

func newVessel(name string) *poseidonv1alpha1.Vessel {
	return &poseidonv1alpha1.Vessel{
		ObjectMeta: metav1.ObjectMeta{
			Name:      name,
			Namespace: "poseidon",
		},
		Spec: poseidonv1alpha1.VesselSpec{},
	}
}

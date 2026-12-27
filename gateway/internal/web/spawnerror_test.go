package web

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"

	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	"github.com/RapidataAI/poseidon-core/gateway/internal/agents"
	"github.com/RapidataAI/poseidon-core/gateway/internal/agents/agentstest"
	"github.com/RapidataAI/poseidon-core/gateway/internal/db"
	"github.com/RapidataAI/poseidon-core/gateway/internal/spawn"
	"github.com/RapidataAI/poseidon-core/gateway/internal/usercreds"
	"github.com/RapidataAI/poseidon-core/gateway/internal/vessel"
	"github.com/RapidataAI/poseidon-core/pkg/k8stest"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
	"github.com/RapidataAI/poseidon-core/pkg/openrouterapi"
)

func sameResponse(t *testing.T, what string, got, want *httptest.ResponseRecorder) {
	t.Helper()
	if got.Code != want.Code || got.Body.String() != want.Body.String() ||
		!reflect.DeepEqual(got.Header(), want.Header()) {
		t.Errorf("%s: WriteSpawnError wrote %d %v %q, core wrote %d %v %q", what,
			got.Code, got.Header(), got.Body, want.Code, want.Header(), want.Body)
	}
}

// The Spawner's refusals are byte for byte the answers the handlers wrote themselves.
func TestWriteSpawnErrorMatchesTheHandlersBytes(t *testing.T) {
	ctx := context.Background()
	h := newTestHandler(t)
	spawner := spawn.New(&db.DB{}, h.userCreds, nil, nil)
	spawner.Agents = h.agents
	spawner.DefaultHarness = agentstest.Harness

	_, err := spawner.Prepare(ctx, moduleapi.SpawnRequest{OwnerID: testUserID("nobody@example.com")})
	got, want := httptest.NewRecorder(), httptest.NewRecorder()
	moduleapi.WriteSpawnError(got, err)
	writeOwnerCredentialError(ctx, want, vessel.ErrNoUserCredentials)
	sameResponse(t, "missing credentials", got, want)

	broken := k8stest.NewBuilder().WithInterceptorFuncs(interceptor.Funcs{
		List: func(context.Context, client.WithWatch, client.ObjectList, ...client.ListOption) error {
			return errors.New("apiserver down")
		},
	}).Build()
	brokenStore := usercreds.NewStore(broken, "poseidon").WithKinds(openrouterapi.CredentialKind)
	brokenSpawner := spawn.New(&db.DB{}, brokenStore, nil, nil)
	brokenSpawner.Agents = agents.New()
	agentstest.Declare(t, brokenSpawner.Agents, brokenStore)
	brokenSpawner.DefaultHarness = agentstest.Harness
	_, err = brokenSpawner.Prepare(ctx, moduleapi.SpawnRequest{OwnerID: testUserID(testUserEmail)})
	got, want = httptest.NewRecorder(), httptest.NewRecorder()
	moduleapi.WriteSpawnError(got, err)
	h.agents, h.userCreds = brokenSpawner.Agents, brokenStore
	_, err = h.sessions.vesselCredentialRefs(ctx, moduleapi.AgentSelection{Harness: agentstest.Harness}, testUserID(testUserEmail))
	moduleapi.WriteHTTPError(want, err)
	sameResponse(t, "credential lookup failure", got, want)

	spawner.Agents = openRouterAgents(t)
	_, err = spawner.Prepare(ctx, moduleapi.SpawnRequest{OwnerID: testUserID(testUserEmail),
		Harness: routerHarness})
	got, want = httptest.NewRecorder(), httptest.NewRecorder()
	moduleapi.WriteSpawnError(got, err)
	// The answer a handler wrote itself before spawning through the Spawner.
	writeJSONError(want, http.StatusPreconditionRequired, "needs_openrouter_key", needsOpenRouterKey)
	sameResponse(t, "no OpenRouter key", got, want)
}

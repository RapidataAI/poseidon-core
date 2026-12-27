package web

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"

	"sigs.k8s.io/controller-runtime/pkg/client"

	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"
	"github.com/RapidataAI/poseidon-core/gateway/internal/agents"
	"github.com/RapidataAI/poseidon-core/gateway/internal/agents/agentstest"
	"github.com/RapidataAI/poseidon-core/gateway/internal/auth"
	"github.com/RapidataAI/poseidon-core/gateway/internal/authz/authztest"
	"github.com/RapidataAI/poseidon-core/gateway/internal/chatstore"
	"github.com/RapidataAI/poseidon-core/gateway/internal/db/dbtest"
	"github.com/RapidataAI/poseidon-core/gateway/internal/packs"
	"github.com/RapidataAI/poseidon-core/gateway/internal/productitems"
	"github.com/RapidataAI/poseidon-core/gateway/internal/usercreds"
	"github.com/RapidataAI/poseidon-core/gateway/internal/vessel"
	"github.com/RapidataAI/poseidon-core/gateway/testdb"
	"github.com/RapidataAI/poseidon-core/pkg/k8stest"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
	"github.com/RapidataAI/poseidon-core/pkg/obs"
	"github.com/RapidataAI/poseidon-core/pkg/openrouterapi"
	"github.com/RapidataAI/poseidon-core/pkg/vesselspec"
	"github.com/google/uuid"
)

type webTestConfig struct {
	objs            []client.Object
	vesselStatus    bool
	image           string
	baseDomain      string
	withUserCreds   bool
	registeredUsers bool
	coreSeams       bool
	withRouter      bool
	cfgMods         []func(*Config)
}

type webTestOption func(*webTestConfig)

func withObjects(objs ...client.Object) webTestOption {
	return func(c *webTestConfig) { c.objs = append(c.objs, objs...) }
}

func withVessels(vessels ...*poseidonv1alpha1.Vessel) webTestOption {
	return func(c *webTestConfig) {
		for _, v := range vessels {
			c.objs = append(c.objs, v)
		}
	}
}

func withVesselStatus() webTestOption {
	return func(c *webTestConfig) { c.vesselStatus = true }
}

func withTestDomain() webTestOption {
	return func(c *webTestConfig) { c.image = "test-image"; c.baseDomain = "poseidon.test.internal" }
}

func withUserCreds() webTestOption {
	return func(c *webTestConfig) { c.withUserCreds = true }
}

func withRegisteredUsers() webTestOption {
	return func(c *webTestConfig) { c.withUserCreds = true; c.registeredUsers = true }
}

func withoutCoreSeams() webTestOption {
	return func(c *webTestConfig) { c.coreSeams = false }
}

func withRouter() webTestOption {
	return func(c *webTestConfig) { c.withRouter = true }
}

func withoutRouter() webTestOption {
	return func(c *webTestConfig) { c.withRouter = false }
}

func withConfig(fn func(*Config)) webTestOption {
	return func(c *webTestConfig) { c.cfgMods = append(c.cfgMods, fn) }
}

// harnessAdmin is the admin signedRequest signs in as, so a test reaches any vessel or chat; everyone else is a member.
const harnessAdmin = "harness-admin@example.com"

// signedRequest is httptest.NewRequest signed in as harnessAdmin.
func signedRequest(method, target string, body io.Reader) *http.Request {
	r := httptest.NewRequest(method, target, body)
	return r.WithContext(auth.WithUser(r.Context(), &auth.User{Sub: "auth0|harness", ID: testUserID(harnessAdmin), Email: harnessAdmin, Name: "Harness"}))
}

func withChatStore(h *Handler, s *chatstore.Store) {
	h.chatStore = s
	h.access.Chats = s
}

func withPacks(h *Handler, r *packs.Resolver, s *packs.Store, c *packs.Catalog) {
	h.packs = r
	h.members = s
	h.packCatalog = c
}

func withMetrics(h *Handler, m *obs.GatewayMetrics) {
	h.metrics = m
	h.ext.SetMetrics(m)
	h.chatExt.SetMetrics(m)
	h.credentials.ext.SetMetrics(m)
	h.channels.SetMetrics(m)
}

// openModules opens every module, which handler tests register without the gateway's permission registry.
type openModules struct{}

func (openModules) Can(context.Context, string, moduleapi.Permission) bool { return true }

func newWebTest(t *testing.T, opts ...webTestOption) (*Handler, client.Client) {
	t.Helper()
	tc := webTestConfig{image: "img", baseDomain: "base", coreSeams: true, withRouter: true}
	for _, opt := range opts {
		opt(&tc)
	}
	b := k8stest.NewBuilder(tc.objs...)
	if tc.vesselStatus {
		b = b.WithStatusSubresource(&poseidonv1alpha1.Vessel{})
	}
	c := b.Build()
	var creds *usercreds.Store
	if tc.withUserCreds {
		creds = usercreds.NewStore(c, "poseidon").WithKinds(openrouterapi.CredentialKind)
	}
	reg := agents.New()
	agentstest.Declare(t, reg, creds)
	database := dbtest.OpenDB(t)
	members := packs.NewStore(database)
	chats := chatstore.New(database)
	harnessPolicy := authztest.New(chats, harnessAdmin).Service()
	cfg := Config{
		K8s:            c,
		Namespace:      "poseidon",
		BaseDomain:     tc.baseDomain,
		UserCreds:      creds,
		ChatStore:      chats,
		Policy:         &harnessPolicy,
		Items:          productitems.New(database),
		Members:        members,
		Agents:         reg,
		DefaultHarness: agentstest.Harness,
	}
	if tc.withRouter {
		cfg.Router = &vessel.Router{
			DefaultHarness: agentstest.Harness,
			Agents:         reg,
			K8s:            c,
			Namespace:      "poseidon",
			VesselImage:    tc.image,
			StorageSize:    vesselspec.DefaultStorageSize,
			Items:          cfg.Items,
		}
	}
	for _, fn := range tc.cfgMods {
		fn(&cfg)
	}
	h := NewHandler(cfg)
	if cfg.Policy == &harnessPolicy {
		h.modulePolicy = openModules{}
	}
	if tc.coreSeams {
		h = withCoreSeams(h)
	}
	if tc.registeredUsers {
		for _, email := range registeredTestUsers {
			agentstest.Give(t, creds, testUserID(email))
		}
	}
	return h, c
}

// testUserID is email's users.id: its row in the test database when there is one, else an id
// derived from the email, so a signed-in test person owns what they create.
func testUserID(email string) string {
	email = moduleapi.NormalizeEmail(email)
	if url := os.Getenv("POSEIDON_TEST_DATABASE_URL"); url != "" && email != "" {
		if pool, err := testdb.SharedPool(url); err == nil {
			var id string
			err := pool.QueryRow(context.Background(), `INSERT INTO users (email, display_name) VALUES ($1, $1)
				ON CONFLICT (email) DO UPDATE SET email = EXCLUDED.email RETURNING id::text`, email).Scan(&id)
			if err == nil {
				return id
			}
		}
	}
	return uuid.NewSHA1(uuid.NameSpaceURL, []byte(email)).String()
}

package web

import (
	"context"
	"net/http"

	corev1 "k8s.io/api/core/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"
	"github.com/RapidataAI/poseidon-core/gateway/internal/access"
	"github.com/RapidataAI/poseidon-core/gateway/internal/agents"
	"github.com/RapidataAI/poseidon-core/gateway/internal/auth"
	"github.com/RapidataAI/poseidon-core/gateway/internal/authz"
	"github.com/RapidataAI/poseidon-core/gateway/internal/chathub"
	"github.com/RapidataAI/poseidon-core/gateway/internal/chatstore"
	"github.com/RapidataAI/poseidon-core/gateway/internal/extpoints"
	"github.com/RapidataAI/poseidon-core/gateway/internal/inbox"
	"github.com/RapidataAI/poseidon-core/gateway/internal/maintenance"
	"github.com/RapidataAI/poseidon-core/gateway/internal/packs"
	"github.com/RapidataAI/poseidon-core/gateway/internal/productitems"
	"github.com/RapidataAI/poseidon-core/gateway/internal/secrets"
	"github.com/RapidataAI/poseidon-core/gateway/internal/usercreds"
	"github.com/RapidataAI/poseidon-core/gateway/internal/vessel"
	"github.com/RapidataAI/poseidon-core/gateway/internal/vesselhooks"
	"github.com/RapidataAI/poseidon-core/pkg/machineprofile"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
	"github.com/RapidataAI/poseidon-core/pkg/obs"
	"github.com/RapidataAI/poseidon-core/pkg/sharedpolicy"
)

// deps holds the configuration and cluster client every sub-handler shares; NewHandler
// builds one.
type deps struct {
	// packs pins each new vessel's pack snapshot; members backs the profile and pack publishing; packCatalog is the image's packs for Settings › What sessions get and the session header.
	packs       *packs.Resolver
	members     *packs.Store
	packCatalog *packs.Catalog
	// packDecisions settles agents' pack proposals and tells the chat that proposed one.
	packDecisions packDecider
	secrets       *secrets.Store
	mcp           *packs.MCPIndex
	// agentProfiles lists the profiles running modules keep in packs (the profile row in Settings).
	agentProfiles func() []AgentProfileSource

	k8s            client.Client
	router         *vessel.Router
	namespace      string
	credentialRefs []poseidonv1alpha1.CredentialRef
	// vessels serves Vessel Gets that may lag a write by the informer's delay; never read-modify-write.
	vessels client.Reader
	// machines are the vessel machine profiles a session may be created on or
	// switched between. The zero value offers only standard.
	machines   machineprofile.Set
	baseDomain string
	// items is the work record.
	items *productitems.Store
	// chatStore records dashboard chat activity and reads people's roles.
	chatStore *chatstore.Store
	// authzPolicy is the gateway's role policy; nil judges on chatStore alone.
	authzPolicy *authz.Service
	// modulePolicy, set by handler tests only, decides modules' permissions in place of the policy.
	modulePolicy permits
	// chatHub fans live assistant replies out to the per-chat SSE endpoint
	// (GET /api/chats/{id}/stream), keyed by the per-chat session key and fed by
	// the /agent/chat/stream ingestion. Nil-safe: when unset the endpoint 503s and
	// the dashboard stays on its transcript poll. Acceleration only.
	chatHub *chathub.Hub
	// sidebarOrgRules is the org's layer of sidebar rules, between the platform's and each person's.
	sidebarOrgRules string
	// inbox serves GET /api/inbox; nil builds core's five buckets from the stores here.
	inbox *inbox.Service
	// prViewerRoles reports how the viewer relates to open PRs (requested review or self-actionable).
	prViewerRoles func(ctx context.Context, userID string, refs []moduleapi.PRRef) map[moduleapi.PRRef]moduleapi.PRViewerRole
	// createHooks shape every vessel the dashboard creates and remount its keys on a credential
	// switch; nil runs none.
	createHooks *vesselhooks.Hooks
	// agents says who serves a provider, harness or model and what a vessel on it mounts.
	agents *agents.Registry
	// defaultHarness runs a dashboard spawn whose request names no harness; "" refuses it.
	defaultHarness poseidonv1alpha1.VesselHarness
	// userCreds resolves people's credential Secrets, the new assignee's on a reassign; nil
	// without OIDC (local dev), where a reassign keeps the shared default creds.
	userCreds *usercreds.Store
	// invalidatePodKey evicts a vessel's cached pod-auth key across gateway replicas; nil is no-op.
	invalidatePodKey func(vessel string)
	// sessionUser revalidates a session cookie on long-lived streams when OIDC/local auth is enabled.
	sessionUser func(*http.Request) (*auth.User, bool)
	// streamAuth lets a stream's re-check read its session in the same query as the rest; nil
	// re-checks each fact on its own.
	streamAuth StreamAuth
	// wakeUser and wakeGate authorize HandleIngressError when OIDC is enabled.
	wakeUser func(*http.Request) (*auth.User, bool)
	wakeGate auth.VesselGate
	// metrics carries the gateway's custom instruments (pkg/obs). Nil-safe:
	// unset (tests, local dev) means every recording is a no-op.
	metrics *obs.GatewayMetrics
	// ext is the session list's registry: lister, overlays, actions, owned annotations.
	ext *extpoints.Sessions
	// chatExt is the chat list's registry: overlays, retention keepers and chat actions.
	chatExt *extpoints.Chats
	// channels carry each chat source that lives outside the dashboard.
	channels *extpoints.Channels
	// access decides who may open a chat or vessel; its store and admins are late-wired.
	access *access.Checker
	// maintenance is the admin-only switch; stop interrupts other people's turns as it turns on.
	maintenance *maintenance.Store
	stop        maintenance.Interrupter
	// sharedPolicy holds the deployment org ceiling/defaults; sharedStore persists user/vessel overrides.
	sharedPolicy sharedpolicy.OrgConfig
	sharedStore  sharedPolicyStore
	// sharedModuleCaps lists the enabled modules' own shared-vessel settings; nil lists none.
	sharedModuleCaps func() []sharedpolicy.Capability
}

// isPodReady checks if the vessel's pod has passed its readiness probe.
func (d *deps) isPodReady(ctx context.Context, podName string) bool {
	if podName == "" {
		return false
	}
	var pod corev1.Pod
	if err := d.k8s.Get(ctx, client.ObjectKey{Namespace: d.namespace, Name: podName}, &pod); err != nil {
		return false
	}
	for _, c := range pod.Status.Conditions {
		if c.Type == corev1.PodReady && c.Status == corev1.ConditionTrue {
			return true
		}
	}
	return false
}

// StreamAuth finds a long-lived stream's session by its cookie in the re-check's own query
// (*auth.Handler).
type StreamAuth interface {
	StreamToken(r *http.Request) (auth.StreamToken, bool)
	Live(s auth.Session) bool
}

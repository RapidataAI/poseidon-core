package server

import (
	"context"
	"net/http"

	"github.com/RapidataAI/poseidon-core/gateway/internal/access"
	"github.com/RapidataAI/poseidon-core/gateway/internal/agentapi"
	"github.com/RapidataAI/poseidon-core/gateway/internal/agents"
	"github.com/RapidataAI/poseidon-core/gateway/internal/chathub"
	"github.com/RapidataAI/poseidon-core/gateway/internal/chatstore"
	"github.com/RapidataAI/poseidon-core/gateway/internal/db"
	"github.com/RapidataAI/poseidon-core/gateway/internal/extpoints"
	"github.com/RapidataAI/poseidon-core/gateway/internal/packs"
	"github.com/RapidataAI/poseidon-core/gateway/internal/productitems"
	"github.com/RapidataAI/poseidon-core/gateway/internal/secrets"
	"github.com/RapidataAI/poseidon-core/gateway/internal/usercreds"
	"github.com/RapidataAI/poseidon-core/gateway/internal/vessel"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
	"github.com/RapidataAI/poseidon-core/pkg/vcsbus"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// agentDeps is what the /agent table is built from. Every field
// is constructed in Run and outlives the registration call.
type agentDeps struct {
	agentAuth         *agentapi.Authenticator
	chatStore         *chatstore.Store
	vcsTokens         func() []moduleapi.WorkloadTokenSource
	itemStore         *productitems.Store
	packsStore        *packs.Store
	packsCache        packs.ArchiveCache
	packCatalog       *packs.Catalog
	k8sClient         client.Client
	namespace         string
	sessionBaseDomain string
	tcpPool           agentapi.TCPPool
	database          *db.DB
	sessionScheme     string
	allowedNamespaces []string
	router            *vessel.Router
	vcs               *vcsbus.Bus
	secretsStore      *secrets.Store
	userCredStore     *usercreds.Store
	prOpener          agentapi.PROpener
	agents            *agents.Registry
	notes             *agentapi.ActionNotes
	chatPoint         *agentapi.ChatPoint
	chatExt           *extpoints.Chats
	channels          *extpoints.Channels
	chatHub           *chathub.Hub
	features          []string
	sidebarRules      func(w http.ResponseWriter, r *http.Request, userID string)
}

// registerAgentRoutes wires the bearer-authenticated /agent/* table onto mux and returns
// the snapshot handler so mountRoutes can settle its active feature list after module Seal.
func registerAgentRoutes(mux *routeMux, d agentDeps) *agentapi.SnapshotHandler {
	chatStreamHandler := &agentapi.ChatStreamHandler{
		Channels: d.channels, ChatStore: d.chatStore, Hub: d.chatHub, Router: d.router, Relays: d.chatPoint,
	}
	mux.Handle("/agent/chat/stream",
		d.agentAuth.HotMiddleware(http.HandlerFunc(chatStreamHandler.HandleStream)))

	// /agent/chat/command records what a slash command printed — the dashboard
	// composer can send /context or /compact, and their output lives only in the
	// pod's TUI otherwise. Dashboard chats only, appended as a system note with no
	// author (it is neither the sender's turn nor the agent's).
	mux.Handle("/agent/chat/command",
		d.agentAuth.Middleware(http.HandlerFunc(chatStreamHandler.HandleCommandOutput)))

	// /agent/chat/title persists a short, model-generated label for one conversation
	// in the calling pod: a per-chat session (keyed, stored on the chat row) or the
	// pod's default session (no key, stored on the Vessel as status.summary). Both
	// come from the same in-pod title pass on the opening prompt.
	chatTitleHandler := &agentapi.ChatTitleHandler{ChatStore: d.chatStore, Router: d.router}
	mux.Handle("/agent/chat/title",
		d.agentAuth.Middleware(http.HandlerFunc(chatTitleHandler.HandleSetTitle)))

	// /agent/question records a question the agent posed (the pre-tool
	// intercept hook on dashboardQuestions vessels) so the dashboard can render it
	// as answerable buttons; the answer comes back via POST /api/sessions/{id}/answer
	// as a follow-up prompt. See docs/design/dashboard-questions.md.
	activity := &agentapi.ActivityStore{
		Router: d.router, Chats: d.chatStore, TurnEnds: d.chatExt, Agents: d.agents, Notes: d.chatPoint,
	}
	questionHandler := &agentapi.QuestionHandler{Router: d.router, Activity: activity}
	mux.Handle("/agent/question",
		d.agentAuth.Middleware(http.HandlerFunc(questionHandler.HandleQuestion)))

	// /agent/snapshot is the pack set poseidon-init assembles the workspace from.
	snapshotHandler := &agentapi.SnapshotHandler{K8s: d.k8sClient, Packs: d.router.Packs, Cache: d.packsCache,
		Features: d.features}
	mux.Handle("/agent/snapshot", d.agentAuth.Middleware(http.HandlerFunc(snapshotHandler.Handle)))

	secretsHandler := &agentapi.SecretsHandler{Store: d.secretsStore, Chats: d.chatStore, VCS: d.vcsTokens}
	mux.Handle("/agent/secrets", d.agentAuth.Middleware(http.HandlerFunc(secretsHandler.Handle)))
	mux.Handle("/agent/secrets/",
		d.agentAuth.Middleware(d.notes.Wrap("/agent/secrets/", http.HandlerFunc(secretsHandler.Handle))))
	packsHandler := &agentapi.PacksHandler{
		Store: d.packsStore, Cache: d.packsCache, Image: d.packCatalog.ImageTree, Chats: d.chatStore,
		Actions: d.chatStore,
	}
	mux.Handle("/agent/packs", d.agentAuth.Middleware(http.HandlerFunc(packsHandler.HandleBundle)))
	mux.Handle("/agent/packs/", d.agentAuth.Middleware(http.HandlerFunc(packsHandler.HandleFiles)))

	keepAliveHandler := &agentapi.KeepAliveHandler{Router: d.router}
	mux.Handle("/agent/keepalive",
		d.agentAuth.Middleware(http.HandlerFunc(keepAliveHandler.HandleKeepAlive)))

	vesselsHandler := &agentapi.VesselsHandler{Router: d.router, Chats: d.chatStore}
	mux.Handle("/agent/vessels", d.agentAuth.Middleware(http.HandlerFunc(vesselsHandler.HandleList)))

	resizeHandler := &agentapi.ResizeHandler{Router: d.router}
	mux.Handle("/agent/resize",
		d.agentAuth.Middleware(d.notes.Wrap("/agent/resize", http.HandlerFunc(resizeHandler.HandleResize))))

	exposeHandler := &agentapi.ExposeHandler{
		Router: d.router, BaseDomain: d.sessionBaseDomain, Scheme: d.sessionScheme, TCP: d.tcpPool,
		Lock: d.database.WithLock,
	}
	mux.Handle("/agent/expose",
		d.agentAuth.Middleware(d.notes.Wrap("/agent/expose", http.HandlerFunc(exposeHandler.HandleExpose))))

	// /agent/pr links a PR to the calling vessel (post-tool hook on
	// `gh pr create`) and flips its work-state building → review; DELETE unlinks one.
	prHandler := &agentapi.PRHandler{Router: d.router, Linked: d.vcs, Chats: d.chatStore, Opener: d.prOpener}
	mux.Handle("/agent/pr",
		d.agentAuth.Middleware(http.HandlerFunc(prHandler.HandlePR)))

	// /agent/pr/watch subscribes (POST) or unsubscribes (DELETE) the calling session to PR wake-ups.
	mux.Handle("/agent/pr/watch",
		d.agentAuth.Middleware(d.notes.Wrap("/agent/pr/watch", http.HandlerFunc(prHandler.HandleWatch))))

	// /agent/pr/open creates a PR server-side as the calling chat's author, with their
	// connected account on d.prOpener, and 428s when they have none. Links the PR itself.
	prOpenHandler := &agentapi.PROpenHandler{
		Router:            d.router,
		Opener:            d.prOpener,
		Chats:             d.chatStore,
		AllowedNamespaces: d.allowedNamespaces,
		Linked:            d.vcs,
	}
	if d.sessionBaseDomain != "" {
		prOpenHandler.SessionBase = d.sessionScheme + "://" + d.sessionBaseDomain
	}
	mux.Handle("/agent/pr/open",
		d.agentAuth.Middleware(d.notes.Wrap("/agent/pr/open", http.HandlerFunc(prOpenHandler.HandlePROpen))))

	// /agent/session/{id}/transcript reads a chat the caller's owner may open. No Admins on this
	// checker: an agent reads what was shared with its owner, never what the admin role alone opens.
	transcriptAccess := &access.Checker{Chats: d.chatStore, K8s: d.k8sClient, Namespace: d.namespace}
	transcriptHandler := &agentapi.TranscriptHandler{K8s: d.k8sClient, Namespace: d.namespace, Chats: d.chatStore,
		Grant: func(ctx context.Context, email string, rec chatstore.ChatRecord) (bool, error) {
			g, err := transcriptAccess.Chat(ctx, email, rec)
			return g.Allowed(), err
		}}
	mux.Handle("/agent/session/",
		d.agentAuth.Middleware(http.HandlerFunc(transcriptHandler.HandleTranscript)))

	// /agent/events takes a harness's canonical events (poseidon-event) and records each in the chat's turn
	// state, status line, transcript, tool log and waiting notice; hot, as it arrives on every tool call.
	eventsHandler := &agentapi.EventsHandler{Activity: activity,
		Status: &agentapi.StatusLine{Hub: d.chatHub, Router: d.router}, Stream: chatStreamHandler,
		Tool:   &agentapi.ToolLog{ChatStore: d.chatStore, Hub: d.chatHub},
		Notify: &agentapi.WaitNotice{Channels: d.channels, Router: d.router, Chats: agentapi.StoredChatIDs(d.chatStore)}}
	mux.Handle("/agent/events", d.agentAuth.HotMiddleware(http.HandlerFunc(eventsHandler.HandleEvent)))

	// /agent/sidebar/rules reads and saves the vessel owner's personal sidebar rules.
	sidebarRulesHandler := &agentapi.SidebarRulesHandler{Chats: d.chatStore, Serve: d.sidebarRules}
	mux.Handle("/agent/sidebar/rules", d.agentAuth.Middleware(
		d.notes.Wrap("/agent/sidebar/rules", http.HandlerFunc(sidebarRulesHandler.Handle))))

	imageHandler := &agentapi.ImageHandler{Store: d.chatStore}
	mux.Handle("/agent/image/",
		d.agentAuth.Middleware(http.HandlerFunc(imageHandler.HandleImage)))
	return snapshotHandler
}

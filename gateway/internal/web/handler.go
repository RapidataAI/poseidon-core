// Package web provides the session management API and reverse proxy for interactive Vessels.
package web

import (
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"slices"
	"strings"
	"time"

	"sigs.k8s.io/controller-runtime/pkg/client"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"
	"github.com/RapidataAI/poseidon-core/gateway/internal/access"
	"github.com/RapidataAI/poseidon-core/gateway/internal/agents"
	"github.com/RapidataAI/poseidon-core/gateway/internal/attention"
	"github.com/RapidataAI/poseidon-core/gateway/internal/auth"
	"github.com/RapidataAI/poseidon-core/gateway/internal/authz"
	"github.com/RapidataAI/poseidon-core/gateway/internal/chathub"
	"github.com/RapidataAI/poseidon-core/gateway/internal/chatstore"
	"github.com/RapidataAI/poseidon-core/gateway/internal/extpoints"
	"github.com/RapidataAI/poseidon-core/gateway/internal/inbox"
	"github.com/RapidataAI/poseidon-core/gateway/internal/maintenance"
	"github.com/RapidataAI/poseidon-core/gateway/internal/packs"
	"github.com/RapidataAI/poseidon-core/gateway/internal/productitems"
	"github.com/RapidataAI/poseidon-core/gateway/internal/promptimg"
	"github.com/RapidataAI/poseidon-core/gateway/internal/secrets"
	"github.com/RapidataAI/poseidon-core/gateway/internal/usercreds"
	"github.com/RapidataAI/poseidon-core/gateway/internal/vessel"
	"github.com/RapidataAI/poseidon-core/gateway/internal/vesselhooks"
	"github.com/RapidataAI/poseidon-core/pkg/machineprofile"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
	"github.com/RapidataAI/poseidon-core/pkg/obs"
	"github.com/RapidataAI/poseidon-core/pkg/sharedpolicy"
	"github.com/RapidataAI/poseidon-core/pkg/vesselspec"
)

// Config carries every dependency NewHandler needs; optional fields may be nil or zero.
type Config struct {
	K8s            client.Client
	Namespace      string
	CredentialRefs []poseidonv1alpha1.CredentialRef
	BaseDomain     string
	Machines       machineprofile.Set
	DefaultHarness poseidonv1alpha1.VesselHarness
	// Vessels reads Vessels for read-only paths that tolerate the informer's lag; nil reads K8s.
	Vessels client.Reader

	Router            *vessel.Router
	UserCreds         *usercreds.Store
	ChatStore         *chatstore.Store
	ChatHub           *chathub.Hub
	Items             *productitems.Store
	Images            *promptimg.Service
	Inbox             *inbox.Service
	PRViewerRoles     func(ctx context.Context, email string, refs []moduleapi.PRRef) map[moduleapi.PRRef]moduleapi.PRViewerRole
	Packs             *packs.Resolver
	Members           *packs.Store
	PackCatalog       *packs.Catalog
	PackDecisions     packDecider
	MCPIndex          *packs.MCPIndex
	Secrets           *secrets.Store
	Agents            *agents.Registry
	AgentProfiles     func() []AgentProfileSource
	Policy            *authz.Service
	CreateHooks       *vesselhooks.Hooks
	Maintenance       *maintenance.Store
	Stop              maintenance.Interrupter
	PodKeyInvalidator func(vessel string)
	SessionUser       func(*http.Request) (*auth.User, bool)
	StreamAuth        StreamAuth
	WakeUser          func(*http.Request) (*auth.User, bool)
	WakeGate          auth.VesselGate
	AccessNotify      func(ctx context.Context, email, text string) error
	PublicURL         string
	Metrics           *obs.GatewayMetrics
	SharedPolicy      *sharedpolicy.OrgConfig
	// SharedCapabilities lists the enabled modules' own shared-vessel settings; nil lists none.
	SharedCapabilities func() []sharedpolicy.Capability
	// SidebarOrgRules is the org's layer of sidebar rules, applied after the platform's.
	SidebarOrgRules string
}

// Handler serves the session management API and dashboard over focused sub-handlers.
type Handler struct {
	*deps
	sessions    *sessionsHandler
	credentials *credentialsHandler
	proxy       *proxyHandler
}

// Access is the checker deciding who may open a chat or vessel.
func (h *Handler) Access() *access.Checker { return h.access }

// SessionPoints is the session list's registry: core's own overlays, and whatever main
// and the modules register before it is sealed.
func (h *Handler) SessionPoints() *extpoints.Sessions { return h.ext }

// HandleSessions routes /api/sessions requests.
func (h *Handler) HandleSessions(w http.ResponseWriter, r *http.Request) {
	h.sessions.HandleSessions(w, r)
}

// HandleChats routes /api/chats requests (list, search, CRUD, transcript, stream, shares, fork, rewind).
func (h *Handler) HandleChats(w http.ResponseWriter, r *http.Request) {
	h.sessions.serveChats(w, r)
}

// HandleSidebar serves GET /api/sidebar: the viewer's chats placed by their rules.
func (h *Handler) HandleSidebar(w http.ResponseWriter, r *http.Request) {
	h.sessions.serveSidebar(w, r)
}

// HandleSidebarRules serves GET and PUT /api/sidebar/rules: the viewer's own rules layer.
func (h *Handler) HandleSidebarRules(w http.ResponseWriter, r *http.Request) {
	h.sessions.serveSidebarRules(w, r)
}

// ServeSidebarRulesFor serves the same GET and PUT for userID, whom the caller has already resolved.
func (h *Handler) ServeSidebarRulesFor(w http.ResponseWriter, r *http.Request, userID string) {
	h.sessions.serveSidebarRulesFor(w, r, userID)
}

// HandleUserCredentials serves GET/PUT/DELETE on /api/user/credentials.
func (h *Handler) HandleUserCredentials(w http.ResponseWriter, r *http.Request) {
	h.credentials.HandleUserCredentials(w, r)
}

// HandleSharedCredentials serves the deployment-wide credential slots on
// /api/shared/credentials[/{kind}] — read by anyone, written by an admin.
func (h *Handler) HandleSharedCredentials(w http.ResponseWriter, r *http.Request) {
	h.credentials.HandleSharedCredentials(w, r)
}

// HandleUserAvatar serves POST/DELETE on /api/user/avatar — the caller's own
// profile image (upload replaces, delete removes).
func (h *Handler) HandleUserAvatar(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodPost, http.MethodPut:
		h.sessions.uploadUserAvatar(w, r)
	case http.MethodDelete:
		h.sessions.deleteUserAvatar(w, r)
	default:
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	}
}

// HandleUserAvatars routes GET /api/users/avatars and GET /api/users/avatar?email=...
func (h *Handler) HandleUserAvatars(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	switch strings.TrimPrefix(r.URL.Path, "/api/users/") {
	case "avatars":
		h.sessions.listUserAvatars(w, r)
	case "avatar":
		h.sessions.serveUserAvatar(w, r)
	default:
		http.NotFound(w, r)
	}
}

// HandleUsers serves GET /api/users — the directory of known Poseidon users
// that powers the reassign picker.
func (h *Handler) HandleUsers(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	h.sessions.listUsers(w, r)
}

// HandleProxy is a fallback for path-based session proxying.
func (h *Handler) HandleProxy(w http.ResponseWriter, r *http.Request) {
	h.proxy.HandleProxy(w, r)
}

// HandleIngressError is invoked by Envoy Gateway's 502-504 redirect to /__poseidon/wake
// when a session subdomain's upstream pod is unavailable.
func (h *Handler) HandleIngressError(w http.ResponseWriter, r *http.Request) {
	h.proxy.HandleIngressError(w, r)
}

// HandleMachines serves GET /api/machines — the enabled machine profiles.
func (h *Handler) HandleMachines(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	writeJSON(w, h.machines.Options())
}

// CredentialPoints is GET /api/user/credentials' registry of module overlays; main hands it to the module host.
func (h *Handler) CredentialPoints() *extpoints.Credentials { return h.credentials.ext }

// TouchActivity updates the Vessel's LastActivityTime to signal liveness.
func (h *Handler) TouchActivity(sessionID string) {
	h.proxy.TouchActivity(sessionID)
}

// NewHandler creates a new web handler from cfg.
func NewHandler(cfg Config) *Handler {
	vessels := cfg.Vessels
	if vessels == nil {
		vessels = cfg.K8s
	}
	checker := &access.Checker{K8s: vessels, Namespace: cfg.Namespace, Chats: cfg.ChatStore}
	if cfg.Policy != nil {
		checker.Policy = *cfg.Policy
	}
	spOrg := sharedpolicy.DefaultOrgConfig(sharedpolicy.CoreCapabilities())
	if cfg.SharedPolicy != nil {
		spOrg = *cfg.SharedPolicy
	}
	var spStore sharedPolicyStore
	if cfg.ChatStore != nil {
		spStore = cfg.ChatStore
	}
	d := &deps{
		k8s:              cfg.K8s,
		vessels:          vessels,
		router:           cfg.Router,
		namespace:        cfg.Namespace,
		credentialRefs:   cfg.CredentialRefs,
		baseDomain:       cfg.BaseDomain,
		machines:         cfg.Machines,
		defaultHarness:   cfg.DefaultHarness,
		userCreds:        cfg.UserCreds,
		chatStore:        cfg.ChatStore,
		chatHub:          cfg.ChatHub,
		sidebarOrgRules:  cfg.SidebarOrgRules,
		items:            cfg.Items,
		inbox:            cfg.Inbox,
		prViewerRoles:    cfg.PRViewerRoles,
		packs:            cfg.Packs,
		members:          cfg.Members,
		packCatalog:      cfg.PackCatalog,
		packDecisions:    cfg.PackDecisions,
		mcp:              cfg.MCPIndex,
		secrets:          cfg.Secrets,
		agents:           cfg.Agents,
		agentProfiles:    cfg.AgentProfiles,
		authzPolicy:      cfg.Policy,
		createHooks:      cfg.CreateHooks,
		maintenance:      cfg.Maintenance,
		stop:             cfg.Stop,
		invalidatePodKey: cfg.PodKeyInvalidator,
		sessionUser:      cfg.SessionUser,
		streamAuth:       cfg.StreamAuth,
		wakeUser:         cfg.WakeUser,
		wakeGate:         cfg.WakeGate,
		metrics:          cfg.Metrics,
		access:           checker,
		sharedPolicy:     spOrg,
		sharedStore:      spStore,
		sharedModuleCaps: cfg.SharedCapabilities,
	}
	actions := &sessionActions{deps: d}
	sessions := &sessionsHandler{
		deps:         d,
		actions:      actions,
		images:       cfg.Images,
		accessNotify: cfg.AccessNotify,
		publicURL:    strings.TrimRight(cfg.PublicURL, "/"),
	}
	sessions.itemMux = sessions.buildItemMux()
	d.ext = extpoints.NewSessions(coreSessionKeys(), slices.Collect(maps.Keys(sessions.coreVerbs)))
	sessions.chatMux = sessions.buildChatMux()
	d.chatExt = extpoints.NewChats(coreChatKeys(), slices.Collect(maps.Keys(sessions.chatCoreVerbs)))
	d.channels = extpoints.NewChannels()
	credentials := &credentialsHandler{
		deps: d,
		ext:  extpoints.NewCredentials(cfg.UserCreds.StatusKeys()),
	}
	if cfg.Metrics != nil {
		d.ext.SetMetrics(cfg.Metrics)
		d.chatExt.SetMetrics(cfg.Metrics)
		credentials.ext.SetMetrics(cfg.Metrics)
		d.channels.SetMetrics(cfg.Metrics)
	}
	proxy := &proxyHandler{deps: d}
	return &Handler{
		deps:        d,
		sessions:    sessions,
		credentials: credentials,
		proxy:       proxy,
	}
}

// sessionResponse is the JSON representation of a session; ?view=summary clears detail fields via compactSummary.
// sessionModeCli is every session's `mode`; the dashboard, open tabs included, shows the terminal only for it.
const sessionModeCli = "cli"

type sessionResponse struct {
	Name     string `json:"name"`
	Phase    string `json:"phase"`
	Ready    bool   `json:"ready"`
	URL      string `json:"url,omitempty"`
	Prompt   string `json:"prompt,omitempty"`
	Summary  string `json:"summary,omitempty"`
	Mode     string `json:"mode"`
	Model    string `json:"model,omitempty"`
	Effort   string `json:"effort,omitempty"`
	Provider string `json:"provider,omitempty"`
	Harness  string `json:"harness,omitempty"`
	// Caps are the harness's chat features; a payload without the vessel's spec omits them.
	Caps        *harnessCapsResponse `json:"caps,omitempty"`
	AgentMode   string               `json:"agentMode,omitempty"`
	StartTime   *string              `json:"startTime,omitempty"`
	Machine     string               `json:"machine,omitempty"`
	LastOOMKill *string              `json:"lastOOMKill,omitempty"`
	LastActive  *string              `json:"lastActive,omitempty"`
	CreatedAt   string               `json:"createdAt"`
	OwnerID     string               `json:"ownerId,omitempty"`
	OwnerName   string               `json:"ownerName,omitempty"`
	OwnerEmail  string               `json:"ownerEmail,omitempty"`
	// Single-session reads only; list responses omit these to avoid per-card Secret/pack lookups.
	Packs  *packs.Header     `json:"packs,omitempty"`
	Logins []moduleapi.Login `json:"logins,omitempty"`
	// CredentialStale: the pod still runs on credentials a switch replaced, until it restarts.
	CredentialStale bool   `json:"credentialStale,omitempty"`
	WorkState       string `json:"workState,omitempty"`
	ItemID          string `json:"itemId,omitempty"`
	Draft           bool   `json:"draft,omitempty"`
	// Why the pod failed while Phase is Failed (VesselStatus.FailureReason).
	FailureReason string `json:"failureReason,omitempty"`
	// Chat is the vessel's own chat; Chats holds each chat's live state, keyed by chat id.
	Chat               string                       `json:"chat,omitempty"`
	Chats              map[string]chatStateResponse `json:"chats,omitempty"`
	PendingQuestions   []pendingQuestionResponse    `json:"pendingQuestions,omitempty"`
	PRs                []prResponse                 `json:"prs,omitempty"`
	ParentRef          string                       `json:"parentRef,omitempty"`
	FeatureRef         string                       `json:"featureRef,omitempty"`
	ExposedURLs        map[string]string            `json:"exposedUrls,omitempty"`
	SessionKey         string                       `json:"sessionKey,omitempty"`
	IdleTimeoutMinutes int32                        `json:"idleTimeoutMinutes,omitempty"`
	KeepWarm           bool                         `json:"keepWarm,omitempty"`
	KeepWarmUntil      *string                      `json:"keepWarmUntil,omitempty"`
	RetainUntil        *string                      `json:"retainUntil,omitempty"`
	StorageSizeGi      int                          `json:"storageSizeGi,omitempty"`
	HasChat            bool                         `json:"hasChat,omitempty"`
	// Non-nil only on ?view=summary so full session responses omit the key.
	NeedsYou *bool `json:"needsYou,omitempty"`
	// BlockDismissed is the block signature the owner cleared from the Inbox (attention.BlockState).
	BlockDismissed string `json:"blockDismissed,omitempty"`

	extra map[string]json.RawMessage
}

type pendingQuestionResponse struct {
	ID        string             `json:"id"`
	ChatID    string             `json:"chatId,omitempty"`
	Questions []questionResponse `json:"questions"`
	Dialog    bool               `json:"dialog,omitempty"`
}

type questionResponse struct {
	Question    string                   `json:"question"`
	Header      string                   `json:"header,omitempty"`
	MultiSelect bool                     `json:"multiSelect,omitempty"`
	Options     []questionOptionResponse `json:"options,omitempty"`
}

type questionOptionResponse struct {
	Label       string `json:"label"`
	Description string `json:"description,omitempty"`
	Preview     string `json:"preview,omitempty"`
}

type chatStateResponse struct {
	Activity        string  `json:"activity,omitempty"`
	ActivitySince   *string `json:"activitySince,omitempty"`
	LastActive      *string `json:"lastActive,omitempty"`
	WaitingReason   string  `json:"waitingReason,omitempty"`
	WaitingKind     string  `json:"waitingKind,omitempty"`
	Undelivered     string  `json:"undelivered,omitempty"`
	Subagents       int32   `json:"subagents,omitempty"`
	BackgroundTasks int32   `json:"backgroundTasks,omitempty"`
	Limit           string  `json:"limit,omitempty"`
	LimitResumeAt   *string `json:"limitResumeAt,omitempty"`
	LastTurnReason  string  `json:"lastTurnReason,omitempty"`
	Model           *string `json:"model,omitempty"`
	Effort          *string `json:"effort,omitempty"`
}

// chatStates is the wire form of v's chats; ended ones are gone already as far as a reader goes.
func chatStates(v *poseidonv1alpha1.Vessel) map[string]chatStateResponse {
	if len(v.Status.Chats) == 0 {
		return nil
	}
	stamp := func(t *metav1.Time) *string {
		if t == nil {
			return nil
		}
		s := t.Format(time.RFC3339)
		return &s
	}
	// A failed or reassigned vessel is never continued, whatever its chats still hold.
	resumeStamp := stamp
	if v.Status.Phase == poseidonv1alpha1.VesselPhaseFailed || vesselspec.ReassignBlocked(v) {
		resumeStamp = func(*metav1.Time) *string { return nil }
	}
	m := make(map[string]chatStateResponse, len(v.Status.Chats))
	for id, c := range v.Status.Chats {
		if c.End {
			continue
		}
		cs := chatStateResponse{Activity: string(c.Activity), ActivitySince: stamp(c.ActivitySince),
			LastActive: stamp(c.LastActive), WaitingReason: c.WaitingReason, WaitingKind: c.WaitingKind,
			Subagents: c.Subagents, BackgroundTasks: c.BackgroundTasks, Limit: c.Limit, LimitResumeAt: resumeStamp(c.LimitResumeAt),
			LastTurnReason: string(c.LastTurnReason), Model: c.Model}
		if c.Undelivered != nil {
			cs.Undelivered = c.Undelivered.Prompt
		}
		if c.Effort != nil {
			e := string(*c.Effort)
			cs.Effort = &e
		}
		m[id] = cs
	}
	return m
}

// prResponse mirrors the linked pull request for the board.
type prResponse struct {
	Repo   string `json:"repo"`
	Number int    `json:"number"`
	State  string `json:"state,omitempty"`
	Draft  bool   `json:"draft,omitempty"`
	URL    string `json:"url,omitempty"`
}

type harnessCapsResponse struct {
	Fork   bool `json:"fork"`
	Rewind bool `json:"rewind"`
}

type sessionListResponse struct {
	Items []sessionResponse `json:"items"`
}

// vesselToResponse renders a Vessel CR's spec and status; render adds the work record
// and the overlays' keys.
func vesselToResponse(v *poseidonv1alpha1.Vessel, ready bool) sessionResponse {
	resp := sessionResponse{
		Name:        v.Name,
		Phase:       string(v.Status.Phase),
		Ready:       ready,
		URL:         v.Status.URL,
		Prompt:      v.Spec.Prompt,
		Summary:     v.Status.Summary,
		Mode:        sessionModeCli,
		Model:       v.Spec.Model,
		Effort:      string(v.Spec.Effort),
		Provider:    string(vesselspec.CanonicalProvider(v.Spec.Provider)),
		Harness:     string(v.Spec.Harness),
		AgentMode:   string(v.Spec.AgentMode),
		CreatedAt:   v.ReadCreationTime().Format(time.RFC3339),
		OwnerID:     v.Spec.OwnerID,
		OwnerName:   v.Spec.OwnerName,
		OwnerEmail:  v.Spec.OwnerEmail,
		ParentRef:   v.Spec.ParentRef,
		FeatureRef:  v.Spec.FeatureRef,
		ExposedURLs: v.Status.ExposedURLs,

		IdleTimeoutMinutes: v.Spec.TimeoutMinutes,
		KeepWarm:           v.Spec.KeepWarm,
		StorageSizeGi:      vesselStorageSizeGi(v),
	}
	if v.Spec.KeepWarmUntil != nil {
		t := v.Spec.KeepWarmUntil.Format(time.RFC3339)
		resp.KeepWarmUntil = &t
	}
	if v.Spec.RetainUntil != nil {
		t := v.Spec.RetainUntil.Format(time.RFC3339)
		resp.RetainUntil = &t
	}
	if v.Status.StartTime != nil {
		t := v.Status.StartTime.Format(time.RFC3339)
		resp.StartTime = &t
	}
	resp.Machine = machineprofile.Normalize(v.Spec.Machine)
	if v.Status.LastOOMKillTime != nil {
		t := v.Status.LastOOMKillTime.Format(time.RFC3339)
		resp.LastOOMKill = &t
	}
	resp.FailureReason = v.Status.FailureReason
	if v.Status.LastActivityTime != nil {
		t := v.Status.LastActivityTime.Format(time.RFC3339)
		resp.LastActive = &t
	}
	h, _ := agents.Harness(string(v.Spec.Harness))
	caps := h.Caps()
	resp.Caps = &harnessCapsResponse{Fork: caps.Fork, Rewind: caps.Rewind}
	resp.Chat = v.Spec.Chat
	resp.Chats = chatStates(v)
	resp.BlockDismissed = v.Annotations[vessel.BlockedDismissAnnotation]
	// Dismiss only sets the annotation and never clears status, so the chat's card honours it here.
	for _, pq := range attention.OpenQuestions(v, v.Annotations[vessel.QuestionDismissAnnotation]) {
		qr := pendingQuestionResponse{ID: pq.ID, Dialog: pq.Dialog}
		qr.ChatID, _ = v.ChatOfSession(pq.SessionKey)
		for _, q := range pq.Questions {
			question := questionResponse{Question: q.Question, Header: q.Header, MultiSelect: q.MultiSelect}
			for _, o := range q.Options {
				question.Options = append(question.Options, questionOptionResponse{Label: o.Label, Description: o.Description, Preview: o.Preview})
			}
			qr.Questions = append(qr.Questions, question)
		}
		resp.PendingQuestions = append(resp.PendingQuestions, qr)
	}
	return resp
}

// writeJSONError emits a structured JSON error so the frontend can dispatch on
// a stable `error` code rather than guessing from status alone.
func writeJSONError(w http.ResponseWriter, status int, code, message string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(map[string]string{
		"error":   code,
		"message": message,
	})
}

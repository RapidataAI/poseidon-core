package web

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"time"

	kerrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"
	"github.com/RapidataAI/poseidon-core/gateway/internal/agents"
	"github.com/RapidataAI/poseidon-core/gateway/internal/auth"
	"github.com/RapidataAI/poseidon-core/gateway/internal/promptimg"
	"github.com/RapidataAI/poseidon-core/pkg/ids"
	"github.com/RapidataAI/poseidon-core/pkg/machineprofile"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
	"github.com/RapidataAI/poseidon-core/pkg/vesselspec"
)

// OpenSubtrees are core routes a module prefix may sit inside: every other first segment
// below /api/sessions/ is a vessel name, below /api/chats/ a chat route id.
func OpenSubtrees() []string { return []string{"/api/sessions/", "/api/chats/"} }

// sessionsHandler serves /api/sessions: list, create, get and delete, core's verbs through
// actions, and a module's verbs through the session point.
type sessionsHandler struct {
	*deps
	actions       *sessionActions
	itemMux       *http.ServeMux
	chatMux       *http.ServeMux
	coreVerbs     map[string]string
	chatCoreVerbs map[string]string
	images        *promptimg.Service
	accessNotify  func(ctx context.Context, email, text string) error
	publicURL     string
}

// HandleSessions routes /api/sessions requests.
func (h *sessionsHandler) HandleSessions(w http.ResponseWriter, r *http.Request) {
	// Strip /api/sessions prefix to get the session ID
	path := strings.TrimPrefix(r.URL.Path, "/api/sessions")
	path = strings.TrimPrefix(path, "/")

	if path == "" {
		switch r.Method {
		case http.MethodGet:
			h.listSessions(w, r)
		case http.MethodPost:
			h.createSession(w, r)
		default:
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		}
		return
	}

	name, verb, _ := strings.Cut(path, "/")
	if !h.gateSkips(r, verb) {
		var ok bool
		if r, ok = h.gateVessel(w, r, name); !ok {
			return
		}
	}
	h.itemMux.ServeHTTP(w, r)
}

// buildItemMux routes everything under /api/sessions/{id}; HandleSessions serves the
// collection root itself.
func (h *sessionsHandler) buildItemMux() *http.ServeMux {
	m := http.NewServeMux()

	h.coreVerbs = map[string]string{}
	// Per-session subresources — all POST, taking the {id} path value.
	sub := func(name string, fn func(http.ResponseWriter, *http.Request, string)) {
		h.coreVerbs[name] = http.MethodPost
		m.HandleFunc("POST /api/sessions/{id}/"+name, func(w http.ResponseWriter, r *http.Request) {
			fn(w, r, r.PathValue("id"))
		})
	}
	sub("reassign", h.actions.handleReassign)
	sub("credentials", h.actions.handleSetCredentials)
	sub("workstate", h.actions.handleSetWorkState)
	sub("dismiss-blocked", h.actions.handleDismissBlocked)
	sub("dismiss-question", h.actions.handleDismissQuestion)
	sub("dismiss-draft-pr", h.actions.handleDismissDraftPR)
	sub("prompt", h.handlePrompt)
	sub("chats", h.handleNewChatOnVessel)
	sub("interrupt", h.handleInterrupt)
	sub("wake", h.handleWake)
	sub("restart", h.handleRestart)
	sub("answer", h.handleAnswer)
	sub("approve-plan", h.handleApprovePlan)
	sub("resend", h.handleResend)
	sub("compact", h.handleCompact)
	sub("model", h.handleSetModel)
	sub("effort", h.handleSetEffort)
	sub("machine", h.handleSetMachine)
	sub("resize", h.handleResizeDisk)
	sub("sleep-settings", h.handleSleepSettings)

	h.coreVerbs["shared-policy"] = "GET, PATCH"
	m.HandleFunc("GET /api/sessions/{id}/shared-policy", func(w http.ResponseWriter, r *http.Request) {
		h.handleSessionSharedPolicy(w, r, r.PathValue("id"))
	})
	m.HandleFunc("PATCH /api/sessions/{id}/shared-policy", func(w http.ResponseWriter, r *http.Request) {
		h.handleSessionSharedPolicy(w, r, r.PathValue("id"))
	})

	// Every other verb is a registered session action; core's literal routes above win.
	m.HandleFunc("/api/sessions/{id}/{action}", func(w http.ResponseWriter, r *http.Request) {
		h.dispatchAction(w, r, r.PathValue("id"), r.PathValue("action"))
	})

	// The session itself.
	m.HandleFunc("GET /api/sessions/{id}", func(w http.ResponseWriter, r *http.Request) {
		h.getSession(w, r, r.PathValue("id"))
	})
	m.HandleFunc("DELETE /api/sessions/{id}", func(w http.ResponseWriter, r *http.Request) {
		h.deleteSession(w, r, r.PathValue("id"))
	})
	return m
}

// serveChats routes /api/chats/… via chatMux. HandleChats on the outer Handler
// delegates here so the chat routes live next to their handlers.
func (h *sessionsHandler) serveChats(w http.ResponseWriter, r *http.Request) {
	r, ok := h.gateChat(w, r)
	if !ok {
		return
	}
	h.chatMux.ServeHTTP(w, r)
}

// buildChatMux registers the Postgres-backed chat front-door routes. "search" and
// "images" are reserved single-segment literals in the {id} position;
// net/http prefers them over the {id} wildcard, so they need no special-casing.
func (h *sessionsHandler) buildChatMux() *http.ServeMux {
	m := http.NewServeMux()
	h.chatCoreVerbs = map[string]string{}
	h.chatRoute(m, "GET /api/chats/search", h.searchChats)
	h.chatRoute(m, "POST /api/chats/images", h.uploadChatImage)
	h.chatRoute(m, "GET /api/chats/{id}", func(w http.ResponseWriter, r *http.Request) {
		h.getChat(w, r, r.PathValue("id"))
	})
	h.chatRoute(m, "PATCH /api/chats/{id}", func(w http.ResponseWriter, r *http.Request) {
		h.renameChat(w, r, r.PathValue("id"))
	})
	h.chatRoute(m, "POST /api/chats/{id}/retitle", func(w http.ResponseWriter, r *http.Request) {
		h.retitleChat(w, r, r.PathValue("id"))
	})
	h.chatRoute(m, "DELETE /api/chats/{id}", func(w http.ResponseWriter, r *http.Request) {
		h.deleteChat(w, r, r.PathValue("id"))
	})
	h.chatRoute(m, "GET /api/chats/{id}/messages", func(w http.ResponseWriter, r *http.Request) {
		h.chatMessages(w, r, r.PathValue("id"))
	})
	h.chatRoute(m, "GET /api/chats/{id}/tools", func(w http.ResponseWriter, r *http.Request) {
		h.chatTools(w, r, r.PathValue("id"))
	})
	h.chatRoute(m, "GET /api/chats/{id}/tools/{tool}", func(w http.ResponseWriter, r *http.Request) {
		h.chatToolDetail(w, r, r.PathValue("id"), r.PathValue("tool"))
	})
	h.chatRoute(m, "GET /api/chats/{id}/shares", func(w http.ResponseWriter, r *http.Request) {
		h.listChatShares(w, r, r.PathValue("id"))
	})
	h.chatRoute(m, "POST /api/chats/{id}/shares", func(w http.ResponseWriter, r *http.Request) {
		h.shareChat(w, r, r.PathValue("id"))
	})
	h.chatRoute(m, "DELETE /api/chats/{id}/shares/{user}", func(w http.ResponseWriter, r *http.Request) {
		h.unshareChat(w, r, r.PathValue("id"), r.PathValue("user"))
	})
	h.chatRoute(m, "PUT /api/chats/{id}/visibility", func(w http.ResponseWriter, r *http.Request) {
		h.setChatVisibility(w, r, r.PathValue("id"))
	})
	h.chatRoute(m, "POST /api/chats/{id}/access-request", func(w http.ResponseWriter, r *http.Request) {
		h.requestChatAccess(w, r, r.PathValue("id"))
	})
	h.chatRoute(m, "DELETE /api/chats/{id}/access-request/{user}", func(w http.ResponseWriter, r *http.Request) {
		h.declineChatAccess(w, r, r.PathValue("id"), r.PathValue("user"))
	})
	h.chatRoute(m, "POST /api/chats/{id}/list", func(w http.ResponseWriter, r *http.Request) {
		h.addChatToList(w, r, r.PathValue("id"))
	})
	h.chatRoute(m, "DELETE /api/chats/{id}/list", func(w http.ResponseWriter, r *http.Request) {
		h.removeChatFromList(w, r, r.PathValue("id"))
	})
	h.chatRoute(m, "POST /api/chats/{id}/read", func(w http.ResponseWriter, r *http.Request) {
		h.setChatRead(w, r, r.PathValue("id"), true)
	})
	h.chatRoute(m, "DELETE /api/chats/{id}/read", func(w http.ResponseWriter, r *http.Request) {
		h.setChatRead(w, r, r.PathValue("id"), false)
	})
	h.chatRoute(m, "POST /api/chats/{id}/complete", func(w http.ResponseWriter, r *http.Request) {
		h.setChatCompleted(w, r, r.PathValue("id"), true)
	})
	h.chatRoute(m, "DELETE /api/chats/{id}/complete", func(w http.ResponseWriter, r *http.Request) {
		h.setChatCompleted(w, r, r.PathValue("id"), false)
	})
	h.chatRoute(m, "POST /api/chats/{id}/unlink-pr", func(w http.ResponseWriter, r *http.Request) {
		h.unlinkChatPR(w, r, r.PathValue("id"))
	})
	h.chatRoute(m, "GET /api/chats/{id}/images/{attID}", func(w http.ResponseWriter, r *http.Request) {
		h.serveChatImage(w, r, r.PathValue("id"), r.PathValue("attID"))
	})
	h.chatRoute(m, "GET /api/chats/{id}/stream", func(w http.ResponseWriter, r *http.Request) {
		h.chatStream(w, r, r.PathValue("id"))
	})
	h.chatRoute(m, "POST /api/chats/{id}/fork", func(w http.ResponseWriter, r *http.Request) {
		h.forkChat(w, r, r.PathValue("id"))
	})
	h.chatRoute(m, "POST /api/chats/{id}/rewind", func(w http.ResponseWriter, r *http.Request) {
		h.rewindChat(w, r, r.PathValue("id"))
	})
	// Every other verb is a module's chat action; core's literal routes above win.
	m.HandleFunc("/api/chats/{id}/{verb}", func(w http.ResponseWriter, r *http.Request) {
		h.dispatchChatAction(w, r, r.PathValue("id"), r.PathValue("verb"))
	})
	return m
}

type createSessionRequest struct {
	StorageSize string `json:"storageSize,omitempty"`
	Prompt      string `json:"prompt,omitempty"`
	// Model is the model identifier passed through to the pod verbatim, an id of the provider's
	// vocabulary. Empty means the harness's default.
	Model string `json:"model,omitempty"`
	// Provider selects the model backend: empty for the harness's own, or a provider a module
	// declares; crossed pairings are refused.
	Provider string `json:"provider,omitempty"`
	// Harness selects the agent binary in the pane, a harness a module declares; empty takes the
	// gateway's default harness.
	Harness string `json:"harness,omitempty"`
	// Effort is the reasoning effort the session launches with (low | medium |
	// high | xhigh | max | ultracode); empty leaves the model on its own default.
	Effort string `json:"effort,omitempty"`
	// Machine is the vessel's machine profile; empty is standard.
	Machine string `json:"machine,omitempty"`
	// Repo optionally scopes the session to one repository: a git clone URL
	// passed through to spec.repos verbatim, so the pod pre-clones it on boot. Empty leaves the agent
	// to clone whatever the prompt calls for.
	Repo string `json:"repo,omitempty"`
	// AgentMode picks the agent's permission posture: "build" (default) lets
	// the agent edit and run freely, "plan" forces plan-only mode. Empty is
	// accepted and treated as "build" so older clients keep working.
	AgentMode string `json:"agentMode,omitempty"`
	// Images are references to images attached to the opening prompt (uploaded up
	// front via POST /api/chats/images). When present, the first prompt is
	// delivered through the queue so the operator can fetch the bytes into the
	// pod before pasting it.
	Images []promptImage `json:"images,omitempty"`
}

// parseProvider maps the wire "provider" string to a VesselProvider; empty is the harness's own.
func parseProvider(s string) (poseidonv1alpha1.VesselProvider, error) {
	return vesselspec.ParseProvider(s)
}

func (h *sessionsHandler) createSession(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()

	var req createSessionRequest
	if r.Body != nil {
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil && !errors.Is(err, io.EOF) {
			writeJSONError(w, http.StatusBadRequest, "bad_request", "invalid JSON body")
			return
		}
	}
	var err error
	if req.Harness, req.Provider, req.Model, err = agents.ApplyDefaultHarness(
		string(h.defaultHarness), req.Harness, req.Provider, req.Model); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid_harness", err.Error())
		return
	}

	agentMode, err := vesselspec.ParseAgentMode(req.AgentMode)
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid_agent_mode", err.Error())
		return
	}

	provider, err := parseProvider(req.Provider)
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid_provider", err.Error())
		return
	}

	harness, err := vesselspec.ParseHarness(req.Harness)
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid_harness", err.Error())
		return
	}
	resolved, err := agents.ResolveProvider(string(harness), string(provider), strings.TrimSpace(req.Provider) != "")
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid_harness", err.Error())
		return
	}
	provider = poseidonv1alpha1.VesselProvider(resolved)

	// Rejected rather than dropped: the harness only warns on a bad --effort and
	// runs anyway, so a typo would otherwise look like it took.
	effort, err := vesselspec.ParseEffort(req.Effort)
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid_effort", err.Error())
		return
	}

	model := strings.TrimSpace(req.Model)
	if model != "" {
		if err := agents.ValidateModel(string(harness), string(provider), model); err != nil {
			writeJSONError(w, http.StatusBadRequest, "invalid_model", err.Error())
			return
		}
	}
	sel := moduleapi.AgentSelection{Provider: string(provider), Harness: string(harness), Model: model}
	if se := h.agents.Check(sel); se != nil {
		writeJSONError(w, se.Status, se.Code, se.Message)
		return
	}

	if !h.machines.Known(req.Machine) {
		writeJSONError(w, http.StatusBadRequest, "invalid_machine", fmt.Sprintf("unknown or disabled machine %q", req.Machine))
		return
	}

	// Extract authenticated user identity (set by auth middleware)
	var owner moduleapi.Person
	if user := auth.UserFromContext(ctx); user != nil {
		owner = moduleapi.Person{ID: user.ID, Email: user.Email, Name: user.Name}
	}

	// Poseidon-level RBAC: spawning a vessel books compute, so it is gated on
	// the caller's roles.
	if !h.rbacAllowed(ctx, moduleapi.CapSpawnVessel) {
		writeJSONError(w, http.StatusForbidden, "forbidden", "your account is not permitted to start a session")
		return
	}

	// A module may refuse an owner without the credential their agent needs: its 428 makes the
	// frontend open that credential's slot and retry on save.
	credentialRefs, err := h.vesselCredentialRefs(ctx, sel, owner.ID)
	if err != nil {
		moduleapi.WriteHTTPError(w, err)
		return
	}

	// When the opening prompt carries images, it still rides the reliable
	// boot-seed path (Spec.Prompt → the agent's initial CLI argument): the
	// delivered text names each image's in-pod path, and Spec.PromptImages
	// carries the refs the entrypoint fetches into the pod before launching
	// the agent. Never enqueue it: a queue delivery pastes into a cold-booting
	// TUI, which can swallow it; a CLI argument can't be dropped.
	useImages := len(req.Images) > 0 && h.images.Enabled()
	specPrompt := req.Prompt
	var promptImages []poseidonv1alpha1.QueuedImage
	if useImages {
		specPrompt, promptImages = promptimg.Delivery(req.Prompt, req.Images)
	}

	var repos []poseidonv1alpha1.RepoRef
	if repo := strings.TrimSpace(req.Repo); repo != "" {
		repos = []poseidonv1alpha1.RepoRef{{URL: repo}}
	}

	v, err := h.spawnDedicatedVessel(ctx, spawnParams{
		model:          model,
		provider:       provider,
		harness:        harness,
		effort:         effort,
		machine:        machineprofile.Normalize(req.Machine),
		agentMode:      agentMode,
		prompt:         specPrompt,
		promptImages:   promptImages,
		repos:          repos,
		owner:          owner,
		credentialRefs: credentialRefs,
		storageSize:    req.StorageSize,
	})
	if err != nil {
		moduleapi.WriteHTTPError(w, err)
		return
	}
	name := v.Name

	// Record the opening prompt as a dashboard chat (keyed on the vessel name, so
	// follow-ups via /prompt accrue to the same row) so this session shows up in
	// the Chat view's Postgres-backed list. Best-effort.
	openingPrompt := strings.TrimSpace(req.Prompt)
	if useImages {
		// Shared image pipeline: record the chat and bind the attachments to the
		// vessel so the in-pod fetch is authorized — the prompt itself boot-seeds
		// via Spec.Prompt, so nothing is enqueued.
		if err := h.images.Record(ctx, name, owner.ID, openingPrompt, req.Images); err != nil {
			slog.ErrorContext(ctx, "createSession: record opening image prompt failed", "name", name, "error", err)
		}
	} else if openingPrompt != "" {
		h.recordDashboardPrompt(ctx, r, name, name, openingPrompt, nil)
	}
	// A dedicated cli session streams its replies (and now its live status) over
	// the per-chat SSE keyed by the vessel name. Publish a booting status so the
	// cold pod-create window — the longest dead-air case — shows progress.
	h.publishBooting(name)

	slog.InfoContext(ctx, "created session",
		"name", name,
		"user", owner.ID,
		"model", model,
		"effort", effort,
		"agent_mode", agentMode,
	)

	resp := sessionResponse{
		Name:      name,
		Phase:     "Running",                 // optimistic: the operator sets Running once the pod is created (no separate Pending)
		URL:       "/sessions/" + name + "/", // gateway loading page; operator updates to subdomain URL
		Mode:      sessionModeCli,
		Model:     v.Spec.Model,
		Machine:   machineprofile.Normalize(v.Spec.Machine),
		AgentMode: string(agentMode),
		CreatedAt: v.ReadCreationTime().Format(time.RFC3339),
	}

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusCreated)
	json.NewEncoder(w).Encode(resp)
}

// vesselCredentialRefs is what a vessel on sel mounts: the shared defaults, what its agent's module
// picks from the owner's credentials, and the keys sel bills against. A missing one is an error.
func (h *sessionsHandler) vesselCredentialRefs(ctx context.Context, sel moduleapi.AgentSelection, ownerID string,
) ([]poseidonv1alpha1.CredentialRef, error) {
	var store agents.Store
	if h.userCreds != nil {
		store = h.userCreds
	}
	refs, missing, err := h.agents.MountAll(ctx, store, sel, moduleapi.ViaDashboard, ownerID, agents.Pick{},
		slices.Clone(h.credentialRefs))
	if err != nil {
		slog.ErrorContext(ctx, "failed to resolve the owner's credentials", "error", err)
		return nil, &moduleapi.HTTPError{Status: http.StatusInternalServerError, Code: "internal",
			Message: "failed to check " + keyLabel(err) + " credential"}
	}
	if missing != nil {
		return nil, &moduleapi.HTTPError{Status: missing.Status, Code: missing.Code, Message: missing.Message}
	}
	return refs, nil
}

// keyLabel names the key a failed lookup was for.
func keyLabel(err error) string {
	if le, ok := errors.AsType[*agents.LookupError](err); ok {
		return le.Label
	}
	return "model key"
}

// spawnParams are the fully-resolved inputs to spawnDedicatedVessel — the owner,
// credential refs, and agent selection for one dedicated vessel.
type spawnParams struct {
	model     string
	provider  poseidonv1alpha1.VesselProvider
	harness   poseidonv1alpha1.VesselHarness
	effort    poseidonv1alpha1.VesselEffort
	machine   string
	agentMode poseidonv1alpha1.VesselAgentMode
	prompt    string
	// promptImages are the image refs attached to an opening prompt (id +
	// in-pod path); the entrypoint fetches them before launching the agent.
	promptImages []poseidonv1alpha1.QueuedImage
	// repos are pre-cloned into the pod's workspace on boot.
	repos          []poseidonv1alpha1.RepoRef
	owner          moduleapi.Person
	credentialRefs []poseidonv1alpha1.CredentialRef
	storageSize    string
}

// spawnDedicatedVessel creates a dedicated vessel; a failure is a *moduleapi.HTTPError.
func (h *sessionsHandler) spawnDedicatedVessel(ctx context.Context, p spawnParams) (*poseidonv1alpha1.Vessel, error) {
	if h.router == nil {
		return nil, &moduleapi.HTTPError{Status: http.StatusServiceUnavailable, Message: "vessel router unavailable"}
	}
	v, err := h.router.CreateVessel(ctx, vesselspec.Options{
		Name:           ids.NewVessel(time.Now()),
		Model:          strings.TrimSpace(p.model),
		Provider:       p.provider,
		Harness:        p.harness,
		Effort:         p.effort,
		Machine:        p.machine,
		AgentMode:      p.agentMode,
		Prompt:         p.prompt,
		PromptImages:   p.promptImages,
		Repos:          p.repos,
		OwnerID:        p.owner.ID,
		OwnerName:      p.owner.Name,
		OwnerEmail:     p.owner.Email,
		CredentialRefs: p.credentialRefs,
		StorageSize:    p.storageSize,
		Snapshot:       h.packs.ResolveOrUnpinned(ctx, p.owner.ID),
	}, false)
	if err != nil {
		slog.ErrorContext(ctx, "failed to create session", "error", err)
		return nil, &moduleapi.HTTPError{Status: http.StatusInternalServerError, Message: "failed to create session"}
	}
	return v, nil
}

func (h *sessionsHandler) getSession(w http.ResponseWriter, r *http.Request, name string) {
	ctx := r.Context()

	var v poseidonv1alpha1.Vessel
	key := client.ObjectKey{Namespace: h.namespace, Name: name}
	if err := h.k8s.Get(ctx, key, &v); err != nil {
		if kerrors.IsNotFound(err) {
			h.writeNoSession(w, r, name)
			return
		}
		slog.ErrorContext(ctx, "failed to get session", "name", name, "error", err)
		http.Error(w, "failed to get session", http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(h.sessionResponseFromDB(ctx, &v))
}

// writeNoSession answers 404, naming to whoever manages the session why its requested vessel never started.
func (h *sessionsHandler) writeNoSession(w http.ResponseWriter, r *http.Request, name string) {
	if h.items != nil && grantFrom(r.Context()).Manages() {
		reason, err := h.items.SpawnFailure(r.Context(), name)
		if err != nil {
			slog.WarnContext(r.Context(), "failed to read why the session did not start", "name", name, "error", err)
		} else if reason != "" {
			writeJSONError(w, http.StatusNotFound, "spawn_failed", "The vessel could not be started: "+reason)
			return
		}
	}
	http.Error(w, "session not found", http.StatusNotFound)
}

// deleteSession ends the session (endSession). A name with no CR and no vessel row gets 403 like any
// other session the caller doesn't own.
func (h *sessionsHandler) deleteSession(w http.ResponseWriter, r *http.Request, name string) {
	ctx := r.Context()
	if !grantFrom(ctx).Manages() {
		writeJSONError(w, http.StatusForbidden, "forbidden", "only the session's owner can delete it")
		return
	}
	found, err := h.endSession(ctx, name)
	if err != nil {
		http.Error(w, "failed to delete session", http.StatusInternalServerError)
		return
	}
	if !found {
		http.Error(w, "session not found", http.StatusNotFound)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// endSession untracks the session's work, archives its chats, deletes its Vessel CR and drops its
// pod key; found is false when it had neither a CR nor work. The caller authorizes.
func (d *deps) endSession(ctx context.Context, name string) (found bool, err error) {
	deleted, err := d.items.DeleteWork(ctx, name)
	if err != nil {
		slog.ErrorContext(ctx, "endSession: untracking the session failed", "name", name, "error", err)
		return false, err
	}
	itemFound := deleted.Tracked || deleted.ArchivedChats > 0
	if itemFound {
		slog.InfoContext(ctx, "dropped session work", "name", name, "card", deleted.CardID, "archived_chats", deleted.ArchivedChats)
	}

	v := &poseidonv1alpha1.Vessel{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: d.namespace},
	}
	crErr := d.k8s.Delete(ctx, v)
	if crErr != nil && !kerrors.IsNotFound(crErr) {
		slog.ErrorContext(ctx, "failed to delete session", "name", name, "error", crErr)
		return itemFound, crErr
	}
	if kerrors.IsNotFound(crErr) && !itemFound {
		return false, nil
	}
	d.dropPodKey(name)
	slog.InfoContext(ctx, "deleted session", "name", name, "feature_found", itemFound)
	return true, nil
}

// deleteVessel deletes a dedicated Vessel CR. An already-gone Vessel is not an error:
// the chat-delete path treats teardown of a missing vessel as success.
func (h *sessionsHandler) deleteVessel(ctx context.Context, name string) error {
	v := &poseidonv1alpha1.Vessel{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: h.namespace},
	}
	if err := h.k8s.Delete(ctx, v); err != nil && !kerrors.IsNotFound(err) {
		return err
	}
	h.dropPodKey(name)
	return nil
}

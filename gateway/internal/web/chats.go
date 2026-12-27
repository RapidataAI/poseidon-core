package web

import (
	"cmp"
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	kerrors "k8s.io/apimachinery/pkg/api/errors"
	"sigs.k8s.io/controller-runtime/pkg/client"

	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"
	"github.com/RapidataAI/poseidon-core/gateway/internal/access"
	"github.com/RapidataAI/poseidon-core/gateway/internal/auth"
	"github.com/RapidataAI/poseidon-core/gateway/internal/authz"
	"github.com/RapidataAI/poseidon-core/gateway/internal/chathub"
	"github.com/RapidataAI/poseidon-core/gateway/internal/chatstate"
	"github.com/RapidataAI/poseidon-core/gateway/internal/chatstore"
	"github.com/RapidataAI/poseidon-core/gateway/internal/prlink"
	"github.com/RapidataAI/poseidon-core/gateway/internal/productitems"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
)

// chatResponse is the JSON view of a Postgres-backed chat for the dashboard list and hydrate endpoints.
type chatResponse struct {
	ID         string `json:"id"`
	Title      string `json:"title,omitempty"`
	Preview    string `json:"preview,omitempty"`
	Source     string `json:"source"`
	Vessel     string `json:"vessel,omitempty"`
	SessionKey string `json:"sessionKey,omitempty"`
	// HostVessel names the pod behind a read-only channel chat when Vessel is empty.
	HostVessel string `json:"hostVessel,omitempty"`
	ThreadURL  string `json:"threadUrl,omitempty"`
	Detached   bool   `json:"detached,omitempty"`
	// OwnerEmail is set only when the chat's author is not the requesting user.
	OwnerEmail   string `json:"ownerEmail,omitempty"`
	CreatedAt    string `json:"createdAt"`
	LastActive   string `json:"lastActive,omitempty"`
	ParentChatID string `json:"parentChatId,omitempty"`
	Unread       bool   `json:"unread,omitempty"`
	Completed    bool   `json:"completed,omitempty"`
	Archived     bool   `json:"archived,omitempty"`
	// Durable work record from Postgres (primary vessel-owning chats only; empty for shared extra sessions).
	WorkState string       `json:"workState,omitempty"`
	PRs       []prResponse `json:"prs,omitempty"`
	// Single-chat hydrate and list-only fields.
	InMyList    bool               `json:"inMyList,omitempty"`
	ViewOnly    bool               `json:"viewOnly,omitempty"`
	Visibility  string             `json:"visibility,omitempty"`
	Live        *sessionResponse   `json:"live,omitempty"`
	HostGone    bool               `json:"hostGone,omitempty"`
	State       string             `json:"state,omitempty"`
	StateReason string             `json:"stateReason,omitempty"`
	WaitingOn   *waitingOnResponse `json:"waitingOn,omitempty"`
	// Siblings are the other chats on the same vessel the caller may open (single-chat GET only):
	// what restarting the vessel would stop.
	Siblings []chatSibling `json:"siblings,omitempty"`
	// Home is set on a sidebar copy (a row in a section that shows chats living elsewhere): the
	// section that holds the chat itself.
	Home string `json:"home,omitempty"`

	extra map[string]json.RawMessage
}

type chatSibling struct {
	ID    string `json:"id"`
	Title string `json:"title"`
}

type waitingOnResponse struct {
	Who  string `json:"who"`
	What string `json:"what,omitempty"`
}

// chatSearchResult adds ownership and match snippet to chatResponse; Preview stays empty in favor of Snippet.
type chatSearchResult struct {
	chatResponse
	Mine    bool   `json:"mine,omitempty"`
	Snippet string `json:"snippet,omitempty"`
}

type chatSearchResponse struct {
	Items []chatSearchResult `json:"items"`
}

type messageResponse struct {
	Role   string            `json:"role"`
	Text   string            `json:"text"`
	Images []messageImageRef `json:"images,omitempty"`
	Usage  *usageResponse    `json:"usage,omitempty"`
	// Relay metadata (Origin/Sender/SenderEmail) comes without AuthorEmail/AuthorName, except on an
	// MCP turn, which names both the person and the client they sent it through.
	Origin      string               `json:"origin,omitempty"`
	Sender      string               `json:"sender,omitempty"`
	SenderEmail string               `json:"senderEmail,omitempty"`
	Action      *chatstore.MsgAction `json:"action,omitempty"`
	AuthorEmail string               `json:"authorEmail,omitempty"`
	AuthorName  string               `json:"authorName,omitempty"`
	Forkable    bool                 `json:"forkable,omitempty"`
	Seq         int64                `json:"seq"`
	CreatedAt   string               `json:"createdAt,omitempty"`
}

type usageResponse struct {
	Input         int64 `json:"input"`
	Output        int64 `json:"output"`
	CacheRead     int64 `json:"cacheRead"`
	CacheCreation int64 `json:"cacheCreation"`
}

type messageImageRef struct {
	ID       string `json:"id"`
	Filename string `json:"filename,omitempty"`
	Mime     string `json:"mime,omitempty"`
}

type messageListResponse struct {
	Items           []messageResponse `json:"items"`
	HasMore         bool              `json:"hasMore,omitempty"`
	OldestSeq       int64             `json:"oldestSeq,omitempty"`
	ContextBaseline int64             `json:"contextBaseline,omitempty"`
}

const maxMessagePage = 500

func (h *sessionsHandler) loadChat(ctx context.Context, w http.ResponseWriter, routeID, logMsg, errMsg, notFoundMsg string) (chatstore.ChatRecord, bool) {
	rec, ok, err := h.chatRecord(ctx, routeID)
	if err != nil {
		slog.ErrorContext(ctx, logMsg, "chat", routeID, "error", err)
		http.Error(w, errMsg, http.StatusInternalServerError)
		return chatstore.ChatRecord{}, false
	}
	if !ok {
		http.Error(w, notFoundMsg, http.StatusNotFound)
		return chatstore.ChatRecord{}, false
	}
	return rec, true
}

type chatMeta struct {
	id, title, preview, source, externalKey, vessel, parentChatID, ownerEmail string
	detached, completed                                                       bool
	createdAt, lastMessageAt                                                  time.Time
}

func (h *sessionsHandler) buildChatResponse(m chatMeta) chatResponse {
	v, key := chatTarget(m.source, m.externalKey, m.vessel, m.detached)
	return chatResponse{
		ID:           m.id,
		Title:        chatstore.Label(m.title),
		Preview:      chatstore.Label(m.preview),
		Source:       m.source,
		Vessel:       v,
		SessionKey:   key,
		HostVessel:   displayHost(m.source, m.vessel),
		ThreadURL:    h.channels.Link(channelChat(m.id, m.source, m.externalKey, m.vessel)),
		Detached:     m.detached,
		OwnerEmail:   m.ownerEmail,
		ParentChatID: m.parentChatID,
		Completed:    m.completed,
		CreatedAt:    m.createdAt.Format(time.RFC3339),
		LastActive:   lastActive(m.lastMessageAt),
	}
}

func applyChatWork(cr *chatResponse, w productitems.ChatWork) {
	cr.WorkState = workStateForStatus(w.Status)
	for _, pr := range w.PRs {
		cr.PRs = append(cr.PRs, prResponse{Repo: pr.Repo, Number: pr.Number, State: pr.State, Draft: pr.Draft, URL: pr.URL})
	}
}

// publishBooting seeds a sticky "booting" status under the chat's hub key on turn dispatch.
func (h *sessionsHandler) publishBooting(key string) {
	if h.chatHub == nil || key == "" {
		return
	}
	h.chatHub.Publish(key, chathub.StatusEvent(chathub.PhaseBooting, bootingLabelDefault))
}

const bootingLabelDefault = "Starting your session…"

// streamKeyFor must match ChatStreamHandler's hub key: sessionKey for extra sessions, else host.
func streamKeyFor(host, sessionKey string) string {
	if sessionKey != "" {
		return sessionKey
	}
	return host
}

// chatList is the chats one person's list holds, each with every input its state and its rule
// facts read; index-aligned.
type chatList struct {
	items   []chatResponse
	summary []chatstore.ChatSummary
	states  []chatstate.Input
	prs     [][]moduleapi.PRRef
	// reads are the modules' chat overlays, index-aligned with items.
	reads []chatOverlayRead
}

func (l chatList) overlayRows() []moduleapi.ChatOverlayRow {
	rows := make([]moduleapi.ChatOverlayRow, len(l.items))
	for i := range l.items {
		rows[i] = moduleapi.ChatOverlayRow{ID: l.items[i].ID, PRs: l.prs[i]}
	}
	return rows
}

// loadChatList reads viewer's chats (at most limit, newest first) with their work, live vessels
// and state, all from batched reads: no read here runs once per chat. grants says which shared
// chats only view.
func (h *sessionsHandler) loadChatList(ctx context.Context, viewer moduleapi.Viewer, limit int32, now time.Time,
	grants *access.Checker) (chatList, error) {
	userID := viewer.UserID
	// Reads that need nothing but the person run side by side; every stage below waits only for
	// what it reads.
	var (
		chats  []chatstore.ChatSummary
		listed error
		byName map[string]*poseidonv1alpha1.Vessel
		wg     sync.WaitGroup
	)
	wg.Go(func() { chats, listed = h.chatStore.ChatsForUser(ctx, userID, limit, 0) })
	wg.Go(func() { byName = h.vesselsByName(ctx) })
	wg.Wait()
	if listed != nil {
		return chatList{}, listed
	}
	channelChats := make([]moduleapi.ChannelChat, len(chats))
	var shared []chatstore.ChatRecord
	var sharedAt []int
	for i, c := range chats {
		channelChats[i] = channelChat(c.ID, c.Source, c.ExternalKey, c.Vessel)
		if c.ViewOnly {
			shared = append(shared, chatstore.ChatRecord{ID: c.ID, AuthorID: c.OwnerID, AuthorEmail: c.OwnerEmail,
				Source: c.Source, ExternalKey: c.ExternalKey, Vessel: c.Vessel})
			sharedAt = append(sharedAt, i)
		}
	}
	owners := make(map[string]string, len(byName))
	for name, v := range byName {
		owners[name] = v.Spec.OwnerID
	}
	// A viewer share row still writes for an admin or the host vessel's owner, as getChat says.
	viewOnly := make([]bool, len(chats))
	wg.Go(func() {
		viewers := grants.ListedViewers(ctx, userID, shared, owners)
		for j, i := range sharedAt {
			viewOnly[i] = viewers[j]
		}
	})
	detached := h.detachedChats(ctx, channelChats)
	items := make([]chatResponse, 0, len(chats))
	// Only primary 1:1 chats own a vessel work record; shared extra sessions do not.
	vesselNames := make([]string, 0, len(chats))
	for i, c := range chats {
		cr := h.buildChatResponse(chatMeta{
			id: c.ID, title: c.Title, preview: c.Preview, source: c.Source, externalKey: c.ExternalKey,
			vessel: c.Vessel, parentChatID: c.ParentChatID, ownerEmail: c.OwnerEmail,
			detached: detached[i], completed: c.Completed, createdAt: c.CreatedAt, lastMessageAt: c.LastMessageAt,
		})
		cr.InMyList = true
		cr.Unread = c.Unread
		items = append(items, cr)
		if wv := workVessel(c.Source, c.Vessel, cr.Vessel, cr.SessionKey); wv != "" {
			vesselNames = append(vesselNames, wv)
		}
	}
	work := h.chatWork(ctx, items, vesselNames)
	wg.Wait()
	for i := range items {
		items[i].ViewOnly = viewOnly[i]
	}
	owns := make(map[string]bool, len(vesselNames))
	for _, n := range vesselNames {
		owns[n] = true
	}
	prs := make([][]moduleapi.PRRef, len(items))
	for i := range items {
		// Keyed by vessel, so an extra session sharing one would be handed the owning chat's card.
		name := cmp.Or(items[i].Vessel, items[i].HostVessel)
		w, ok := work[name]
		if items[i].SessionKey != "" || !ok || !owns[name] {
			continue
		}
		applyChatWork(&items[i], w)
		for _, pr := range w.PRs {
			prs[i] = append(prs[i], moduleapi.PRRef{Provider: pr.Provider, Repo: pr.Repo, Number: pr.Number})
		}
	}
	list := chatList{items: items, summary: chats, prs: prs}
	// The modules' chat overlays read only ids and PRs, so they run beside the live state.
	wg.Go(func() { list.reads = h.readChatOverlays(ctx, viewer, list.overlayRows()) })
	h.attachLive(ctx, viewer, items, work, byName)
	list.states = h.attachState(ctx, userID, items, now)
	wg.Wait()
	return list, nil
}

// vesselsByName is the namespace's Vessels by name, nil when the list failed.
func (h *sessionsHandler) vesselsByName(ctx context.Context) map[string]*poseidonv1alpha1.Vessel {
	var vessels poseidonv1alpha1.VesselList
	if err := h.k8s.List(ctx, &vessels, client.InNamespace(h.namespace)); err != nil {
		slog.ErrorContext(ctx, "chats: list vessels failed", "error", err)
		return nil
	}
	byName := make(map[string]*poseidonv1alpha1.Vessel, len(vessels.Items))
	for i := range vessels.Items {
		byName[vessels.Items[i].Name] = &vessels.Items[i]
	}
	return byName
}

// attachLive sets each chat's Live from its vessel's CR in byName (nil: the list failed, so none),
// and HostGone from work; a nil work (a failed read) leaves HostGone unset, so the sidebar shows
// "unknown" rather than gone.
func (h *sessionsHandler) attachLive(ctx context.Context, viewer moduleapi.Viewer, items []chatResponse, work map[string]productitems.ChatWork,
	byName map[string]*poseidonv1alpha1.Vessel) {
	var records map[string]productitems.WorkRecord
	if work != nil {
		records = make(map[string]productitems.WorkRecord, len(work))
	}
	for name, w := range work {
		if rec, ok := w.Record(); ok {
			records[name] = rec
		}
	}
	for i := range items {
		if w, ok := work[cmp.Or(items[i].Vessel, items[i].HostVessel)]; ok {
			items[i].HostGone = w.Gone
		}
	}
	if byName == nil {
		return
	}
	rows := []*row{}
	byHost := map[string]*row{}
	for _, c := range items {
		host := cmp.Or(c.Vessel, c.HostVessel)
		if v := byName[host]; v != nil && byHost[host] == nil {
			byHost[host] = liveRow(v, false)
			rows = append(rows, byHost[host])
		}
	}
	h.render(ctx, viewer, rows, renderOpts{
		CardOptions: moduleapi.CardOptions{WorkRecord: true, Pending: true}, feed: "chats", work: records})
	for i := range items {
		host := cmp.Or(items[i].Vessel, items[i].HostVessel)
		if host == "" {
			continue
		}
		if r := byHost[host]; r != nil {
			items[i].Live = &r.resp
		}
	}
}

// chatWork reads the vessels rows behind items: their hosts' and the work vessels'.
func (h *sessionsHandler) chatWork(ctx context.Context, items []chatResponse, vesselNames []string) map[string]productitems.ChatWork {
	names := slices.Clone(vesselNames)
	for _, c := range items {
		if host := cmp.Or(c.Vessel, c.HostVessel); host != "" {
			names = append(names, host)
		}
	}
	if len(names) == 0 {
		return nil
	}
	slices.Sort(names)
	work, err := h.items.ChatWorkByVessels(ctx, slices.Compact(names))
	if err != nil {
		slog.ErrorContext(ctx, "chats: read vessels failed", "error", err)
		return nil
	}
	return work
}

// searchChats serves GET /api/chats/search?q=[&scope=team]; returns empty when blank.
func (h *sessionsHandler) searchChats(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	query := strings.TrimSpace(r.URL.Query().Get("q"))
	team := r.URL.Query().Get("scope") == "team"
	user := auth.UserFromContext(ctx)
	if query == "" || user == nil || strings.TrimSpace(user.ID) == "" {
		writeJSON(w, chatSearchResponse{Items: []chatSearchResult{}})
		return
	}

	scope := chatstore.SearchMine
	if team {
		scope = chatstore.SearchTeam
		if h.policy().Can(ctx, user.ID, moduleapi.PermOpenAnyChat) {
			scope = chatstore.SearchAll
		}
	}
	hits, err := h.chatStore.SearchChats(ctx, user.ID, query, scope, 0)
	if err != nil {
		slog.ErrorContext(ctx, "chats: search failed", "error", err)
		http.Error(w, "failed to search chats", http.StatusInternalServerError)
		return
	}

	items := make([]chatSearchResult, 0, len(hits))
	for _, c := range hits {
		owner := c.OwnerEmail
		if c.Mine {
			owner = ""
		}
		items = append(items, chatSearchResult{
			chatResponse: h.buildChatResponse(chatMeta{
				id: c.ID, title: c.Title, source: c.Source, externalKey: c.ExternalKey,
				vessel: c.Vessel, parentChatID: c.ParentChatID, ownerEmail: owner,
				completed: c.Completed, createdAt: c.CreatedAt, lastMessageAt: c.LastMessageAt,
			}),
			Mine:    c.Mine,
			Snippet: c.Snippet,
		})
	}
	writeJSON(w, chatSearchResponse{Items: items})
}

// lastActive renders a chat's last-activity stamp, or "" when it has none.
func lastActive(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.Format(time.RFC3339)
}

// deleteChat serves DELETE /api/chats/{id}: archives an owned chat subtree + tears down hosts, or dismisses a share.
func (h *sessionsHandler) deleteChat(w http.ResponseWriter, r *http.Request, chatID string) {
	ctx := r.Context()
	user, ok := requireUser(w, r)
	if !ok {
		return
	}

	hosts, ok, err := h.chatStore.ArchiveChatTreeForOwner(ctx, chatID, user.ID)
	if err != nil {
		slog.ErrorContext(ctx, "chats: archive failed", "chat", chatID, "error", err)
		http.Error(w, "failed to delete chat", http.StatusInternalServerError)
		return
	}
	if !ok {
		removed, err := h.chatStore.RemoveChatShareForRecipient(ctx, chatID, user.ID)
		if err != nil {
			slog.ErrorContext(ctx, "chats: dismiss shared failed", "chat", chatID, "error", err)
			http.Error(w, "failed to delete chat", http.StatusInternalServerError)
			return
		}
		if !removed {
			http.Error(w, "chat not found", http.StatusNotFound)
			return
		}
		slog.InfoContext(ctx, "dismissed shared chat", "chat", chatID)
		w.WriteHeader(http.StatusNoContent)
		return
	}

	// Best-effort after archive commits so retries never fail on already-archived descendants.
	h.deleteChatFeatures(ctx, chatID, hosts)
	for _, host := range hosts {
		h.teardownChatHost(ctx, chatID, host)
	}

	slog.InfoContext(ctx, "deleted chat", "chat", chatID, "archived", len(hosts))
	w.WriteHeader(http.StatusNoContent)
}

type renameChatRequest struct {
	Title string `json:"title"`
}

const maxChatTitleLen = 200

// renameChat serves PATCH /api/chats/{id} (author-only); leaves last_message_at untouched.
func (h *sessionsHandler) renameChat(w http.ResponseWriter, r *http.Request, chatID string) {
	ctx := r.Context()
	user, ok := requireUser(w, r)
	if !ok {
		return
	}

	var req renameChatRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "invalid request body", http.StatusBadRequest)
		return
	}
	title := strings.TrimSpace(req.Title)
	if title == "" {
		http.Error(w, "title must not be empty", http.StatusBadRequest)
		return
	}
	if runes := []rune(title); len(runes) > maxChatTitleLen {
		title = strings.TrimSpace(string(runes[:maxChatTitleLen]))
	}

	ok, err := h.chatStore.RenameChatForOwner(ctx, chatID, user.ID, title)
	if err != nil {
		slog.ErrorContext(ctx, "chats: rename failed", "chat", chatID, "error", err)
		http.Error(w, "failed to rename chat", http.StatusInternalServerError)
		return
	}
	if !ok {
		http.Error(w, "chat not found", http.StatusNotFound)
		return
	}
	writeJSON(w, chatResponse{ID: chatID, Title: chatstore.Label(title)})
}

// setChatRead serves POST/DELETE /api/chats/{id}/read for the caller's own read marker.
func (h *sessionsHandler) setChatRead(w http.ResponseWriter, r *http.Request, routeID string, read bool) {
	ctx := r.Context()
	user, ok := requireUser(w, r)
	if !ok {
		return
	}
	ok, err := h.chatStore.SetChatRead(ctx, routeID, user.ID, read)
	if err != nil {
		slog.ErrorContext(ctx, "chats: set read state failed", "chat", routeID, "read", read, "error", err)
		http.Error(w, "failed to set read state", http.StatusInternalServerError)
		return
	}
	if !ok {
		http.NotFound(w, r)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// unlinkChatPR serves POST /api/chats/{id}/unlink-pr {repo, number}: the author drops a PR
// the chat never opened from its PR badge.
func (h *sessionsHandler) unlinkChatPR(w http.ResponseWriter, r *http.Request, routeID string) {
	ctx := r.Context()
	user, ok := requireUser(w, r)
	if !ok {
		return
	}
	if h.router == nil {
		http.Error(w, "PR links unavailable", http.StatusServiceUnavailable)
		return
	}
	var req struct {
		Provider string `json:"provider"`
		Repo     string `json:"repo"`
		Number   int    `json:"number"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || strings.TrimSpace(req.Repo) == "" || req.Number <= 0 {
		writeJSONError(w, http.StatusBadRequest, "bad_request", "repo and a positive number are required")
		return
	}
	rec, ok, err := h.chatRecord(ctx, routeID)
	if err != nil {
		slog.ErrorContext(ctx, "chats: load for unlink-pr failed", "chat", routeID, "error", err)
		http.Error(w, "failed to load chat", http.StatusInternalServerError)
		return
	}
	if !ok || rec.AuthorID != user.ID {
		http.NotFound(w, r)
		return
	}
	vessel, key := chatTarget(rec.Source, rec.ExternalKey, rec.Vessel, false)
	if vessel == "" {
		vessel = displayHost(rec.Source, rec.Vessel)
	}
	found, err := prlink.Unlink(ctx, h.router, vessel, key, strings.TrimSpace(req.Provider), strings.TrimSpace(req.Repo), req.Number)
	if err != nil {
		slog.ErrorContext(ctx, "chats: unlink-pr failed", "chat", routeID, "error", err)
		http.Error(w, "failed to unlink PR", http.StatusInternalServerError)
		return
	}
	if !found {
		writeJSONError(w, http.StatusNotFound, "not_linked", "this chat has no such PR linked")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// setChatCompleted serves POST/DELETE /api/chats/{id}/complete (author-only).
func (h *sessionsHandler) setChatCompleted(w http.ResponseWriter, r *http.Request, routeID string, completed bool) {
	ctx := r.Context()
	user, ok := requireUser(w, r)
	if !ok {
		return
	}
	ok, err := h.chatStore.SetChatCompletedForOwner(ctx, routeID, user.ID, completed)
	if err != nil {
		slog.ErrorContext(ctx, "chats: set completed failed", "chat", routeID, "completed", completed, "error", err)
		http.Error(w, "failed to set completed state", http.StatusInternalServerError)
		return
	}
	if !ok {
		http.NotFound(w, r)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// deleteChatFeatures best-effort untracks primary vessels of archived chats (skips shared extra sessions).
func (h *sessionsHandler) deleteChatFeatures(ctx context.Context, chatID string, hosts []chatstore.ChatHost) {
	var vessels []string
	for _, host := range hosts {
		if vessel, sessionKey := chatstore.ResolveTarget(host.Source, host.ExternalKey, host.Vessel); vessel != "" && sessionKey == "" {
			vessels = append(vessels, vessel)
		}
	}
	if len(vessels) == 0 {
		return
	}
	cards, err := h.items.UntrackVessels(ctx, vessels)
	if err != nil {
		slog.ErrorContext(ctx, "chats: untracking the chat's vessels failed", "chat", chatID, "vessels", vessels, "error", err)
		return
	}
	if len(cards) > 0 {
		slog.InfoContext(ctx, "untracked work with chat", "chat", chatID, "cards", cards)
	}
}

// teardownChatHost best-effort stops an extra session or deletes a dedicated vessel.
func (h *sessionsHandler) teardownChatHost(ctx context.Context, chatID string, host chatstore.ChatHost) {
	vessel, sessionKey := chatstore.ResolveTarget(host.Source, host.ExternalKey, host.Vessel)
	switch {
	case vessel != "" && sessionKey != "":
		if h.router == nil {
			slog.WarnContext(ctx, "chats: chat router unavailable; archived without session teardown", "chat", chatID)
			return
		}
		if err := h.router.EndChat(ctx, vessel, chatID); err != nil {
			slog.ErrorContext(ctx, "chats: chat session teardown failed", "chat", chatID, "vessel", vessel, "session", sessionKey, "error", err)
		}
	case vessel != "":
		if err := h.deleteVessel(ctx, vessel); err != nil {
			slog.ErrorContext(ctx, "chats: dedicated vessel teardown failed", "chat", chatID, "vessel", vessel, "error", err)
		}
	}
}

// chatMessages serves GET /api/chats/{id}/messages (full transcript, or paged with limit/before).
func (h *sessionsHandler) chatMessages(w http.ResponseWriter, r *http.Request, chatID string) {
	ctx := r.Context()
	if _, ok := requireUser(w, r); !ok {
		return
	}
	rec, ok := h.loadChat(ctx, w, chatID, "chats: authorize messages read failed", "failed to load messages", "chat not found")
	if !ok {
		return
	}
	limit, before, ok := messagePageParams(r)
	if !ok {
		http.Error(w, "limit and before must be non-negative integers", http.StatusBadRequest)
		return
	}

	var (
		msgs    []chatstore.Msg
		hasMore bool
		err     error
	)
	if limit > 0 {
		msgs, hasMore, err = h.chatStore.MessagePage(ctx, rec.ID, before, limit)
	} else {
		msgs, err = h.chatStore.Messages(ctx, rec.ID)
	}
	if err != nil {
		slog.ErrorContext(ctx, "chats: load messages failed", "chat", chatID, "error", err)
		http.Error(w, "failed to load messages", http.StatusInternalServerError)
		return
	}

	items := make([]messageResponse, 0, len(msgs))
	for _, m := range msgs {
		mr := messageResponse{Role: m.Role, Text: m.Text, Origin: m.Origin, Sender: m.Sender, SenderEmail: m.SenderEmail, Action: m.Action, AuthorEmail: m.AuthorEmail, AuthorName: m.AuthorName, Forkable: m.TranscriptUUID != "", Seq: m.Seq}
		for _, img := range m.Images {
			mr.Images = append(mr.Images, messageImageRef{ID: img.ID, Filename: img.Filename, Mime: img.Mime})
		}
		if m.Usage != nil {
			mr.Usage = &usageResponse{
				Input:         m.Usage.Input,
				Output:        m.Usage.Output,
				CacheRead:     m.Usage.CacheRead,
				CacheCreation: m.Usage.CacheCreation,
			}
		}
		if !m.CreatedAt.IsZero() {
			mr.CreatedAt = m.CreatedAt.Format(time.RFC3339)
		}
		items = append(items, mr)
	}
	resp := messageListResponse{Items: items, HasMore: hasMore}
	if len(items) > 0 {
		resp.OldestSeq = items[0].Seq
	}
	if before == 0 {
		if base, ok, err := h.chatStore.ContextBaseline(ctx, rec.ID); err != nil {
			slog.WarnContext(ctx, "chats: load context baseline failed", "chat", chatID, "error", err)
		} else if ok {
			resp.ContextBaseline = base
		}
	}
	writeJSON(w, resp)
}

// messagePageParams parses optional non-negative limit (0 = full) and before (0 = tail).
func messagePageParams(r *http.Request) (limit int32, before int64, ok bool) {
	if raw := strings.TrimSpace(r.URL.Query().Get("limit")); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 0 {
			return 0, 0, false
		}
		limit = int32(min(n, maxMessagePage))
	}
	if raw := strings.TrimSpace(r.URL.Query().Get("before")); raw != "" {
		n, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || n < 0 {
			return 0, 0, false
		}
		before = n
	}
	return limit, before, true
}

// toolEventsResponse is a page of a chat's tool calls, oldest first.
type toolEventsResponse struct {
	Items []chatstore.ToolEvent `json:"items"`
}

// chatTools serves GET /api/chats/{id}/tools?after=<id>: the tool calls its agent made, the ones
// after the last id the reader holds. Readable by whoever may read the transcript.
func (h *sessionsHandler) chatTools(w http.ResponseWriter, r *http.Request, chatID string) {
	ctx := r.Context()
	if _, ok := requireUser(w, r); !ok {
		return
	}
	var after int64
	if raw := strings.TrimSpace(r.URL.Query().Get("after")); raw != "" {
		n, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || n < 0 {
			http.Error(w, "after must be a non-negative integer", http.StatusBadRequest)
			return
		}
		after = n
	}
	rec, ok := h.loadChat(ctx, w, chatID, "chats: authorize tools read failed", "failed to load tool calls", "chat not found")
	if !ok {
		return
	}
	events, err := h.chatStore.ToolEvents(ctx, rec.ID, after, chatstore.MaxToolEventsPage)
	if err != nil {
		slog.ErrorContext(ctx, "chats: load tool calls failed", "chat", chatID, "error", err)
		http.Error(w, "failed to load tool calls", http.StatusInternalServerError)
		return
	}
	writeJSON(w, toolEventsResponse{Items: events})
}

// chatToolDetail serves GET /api/chats/{id}/tools/{n}: the whole call behind one step of "What I
// did", read when the reader opens it. Readable by whoever may read the transcript.
func (h *sessionsHandler) chatToolDetail(w http.ResponseWriter, r *http.Request, chatID, rawID string) {
	ctx := r.Context()
	if _, ok := requireUser(w, r); !ok {
		return
	}
	id, err := strconv.ParseInt(rawID, 10, 64)
	if err != nil || id <= 0 {
		http.Error(w, "tool call id must be a positive integer", http.StatusBadRequest)
		return
	}
	rec, ok := h.loadChat(ctx, w, chatID, "chats: authorize tool detail read failed", "failed to load tool call", "chat not found")
	if !ok {
		return
	}
	detail, err := h.chatStore.ToolEventDetail(ctx, rec.ID, id)
	if err != nil {
		slog.ErrorContext(ctx, "chats: load tool detail failed", "chat", chatID, "tool", id, "error", err)
		http.Error(w, "failed to load tool call", http.StatusInternalServerError)
		return
	}
	if detail == nil {
		http.Error(w, "tool call not found", http.StatusNotFound)
		return
	}
	writeJSON(w, detail)
}

// getChat serves GET /api/chats/{id} with durable work metadata.
func (h *sessionsHandler) getChat(w http.ResponseWriter, r *http.Request, routeID string) {
	ctx := r.Context()
	user, ok := requireUser(w, r)
	if !ok {
		return
	}
	rec, ok := h.loadChat(ctx, w, routeID, "chats: authorize get failed", "failed to load chat", "chat not found")
	if !ok {
		return
	}
	resp, err := h.chatDetail(ctx, user.ID, rec, grantFrom(ctx))
	if err != nil {
		slog.ErrorContext(ctx, "chats: resolve in-list failed", "chat", routeID, "error", err)
		http.Error(w, "failed to load chat", http.StatusInternalServerError)
		return
	}
	resp.Siblings = h.vesselSiblings(ctx, user.ID, rec)
	writeJSON(w, resp)
}

// chatDetail is rec as userID, holding grant g, sees it in its header: whose it is, its work and PRs.
func (h *sessionsHandler) chatDetail(ctx context.Context, userID string, rec chatstore.ChatRecord, g access.Grant) (chatResponse, error) {
	detached := h.detachedChat(ctx, recordChat(rec))
	ownerEmail := ""
	inMyList := true
	if rec.AuthorID != userID {
		ownerEmail = rec.AuthorEmail
		var err error
		if inMyList, err = h.chatStore.ChatRecordInUserList(ctx, rec, userID); err != nil {
			return chatResponse{}, err
		}
	}
	resp := h.buildChatResponse(chatMeta{
		id: rec.ID, title: rec.Title, preview: rec.Preview, source: rec.Source, externalKey: rec.ExternalKey,
		vessel: rec.Vessel, parentChatID: rec.ParentChatID, ownerEmail: ownerEmail,
		detached: detached, completed: rec.Completed, createdAt: rec.CreatedAt, lastMessageAt: rec.LastMessageAt,
	})
	resp.InMyList = inMyList
	resp.ViewOnly = g == access.Viewer
	resp.Archived = rec.Archived
	if rec.Visibility == chatstore.VisibilityOrg {
		resp.Visibility = rec.Visibility
	}
	if wv := workVessel(rec.Source, rec.Vessel, resp.Vessel, resp.SessionKey); wv != "" {
		if work, err := h.items.ChatWorkByVessels(ctx, []string{wv}); err != nil {
			slog.WarnContext(ctx, "chats: resolve work record failed", "chat", rec.ID, "error", err)
		} else if wrec, ok := work[wv]; ok {
			applyChatWork(&resp, wrec)
		}
	}
	return resp, nil
}

// vesselSiblings are the other chats on rec's vessel that userID may open; a failed read lists none.
func (h *sessionsHandler) vesselSiblings(ctx context.Context, userID string, rec chatstore.ChatRecord) []chatSibling {
	if rec.Vessel == "" {
		return nil
	}
	on, err := h.chatStore.ChatsOnVessel(ctx, rec.Vessel)
	if err != nil {
		slog.WarnContext(ctx, "chats: list the vessel's chats failed", "chat", rec.ID, "error", err)
		return nil
	}
	var out []chatSibling
	for _, o := range on {
		if o.ID == rec.ID {
			continue
		}
		if g, err := h.access.Chat(ctx, userID, o); err == nil && g.Allowed() {
			out = append(out, chatSibling{ID: o.ID, Title: cmp.Or(chatstore.Label(o.Title), chatstore.Label(o.Preview))})
		}
	}
	return out
}

type sseEvent struct {
	Type      string `json:"type"`
	MessageID string `json:"messageId,omitempty"`
	Text      string `json:"text,omitempty"`
	Phase     string `json:"phase,omitempty"`
	Label     string `json:"label,omitempty"`
}

// chatStream serves GET /api/chats/{id}/stream (SSE); non-2xx suppresses EventSource retry.
func (h *sessionsHandler) chatStream(w http.ResponseWriter, r *http.Request, chatID string) {
	ctx := r.Context()
	if h.chatHub == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "stream_unavailable", "live streaming is not available")
		return
	}
	user, ok := requireUser(w, r)
	if !ok {
		return
	}
	rec, ok := h.loadChat(ctx, w, chatID, "chats: resolve stream target failed", "failed to resolve chat", "chat not found")
	if !ok {
		return
	}
	host, sessionKey := chatTarget(rec.Source, rec.ExternalKey, rec.Vessel, h.detachedChat(ctx, recordChat(rec)))
	streamKey := streamKeyFor(host, sessionKey)
	if streamKey == "" {
		writeJSONError(w, http.StatusConflict, "not_streamable", "this chat does not stream live replies")
		return
	}

	flusher, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "streaming unsupported", http.StatusInternalServerError)
		return
	}

	// Reconcile before Subscribe so a dead sticky status is cleared before replay.
	h.reconcileStickyStatus(ctx, host, sessionKey, streamKey)
	h.seedSchedulingStatus(ctx, host, sessionKey, streamKey)
	events, cancel := h.chatHub.Subscribe(streamKey)
	defer cancel()
	h.metrics.StreamStarted(ctx, "sse")
	defer h.metrics.StreamEnded(ctx, "sse")

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	flusher.Flush()

	enc := json.NewEncoder(w)
	var msgID int64
	writeEvent := func(ev sseEvent) bool {
		if _, err := w.Write([]byte("data: ")); err != nil {
			return false
		}
		if err := enc.Encode(ev); err != nil {
			return false
		}
		if _, err := w.Write([]byte("\n")); err != nil {
			return false
		}
		flusher.Flush()
		return true
	}

	ping := time.NewTicker(20 * time.Second)
	defer ping.Stop()
	var pingCount int

	for {
		select {
		case <-ctx.Done():
			return
		case ev, open := <-events:
			if !open {
				return
			}
			if ev.Kind == chathub.KindStatus {
				if !writeEvent(sseEvent{Type: "status", Phase: ev.Phase, Label: ev.Label}) {
					return
				}
				continue
			}
			if ev.Kind == chathub.KindTool {
				if !writeEvent(sseEvent{Type: "tool"}) {
					return
				}
				continue
			}
			msgID++
			id := "chat-msg-" + strconv.FormatInt(msgID, 10)
			if !writeEvent(sseEvent{Type: "delta", MessageID: id, Text: ev.Text}) {
				return
			}
			if !writeEvent(sseEvent{Type: "message-end", MessageID: id}) {
				return
			}
		case <-ping.C:
			pingCount++
			if pingCount%3 == 0 && !h.verifyStreamAccess(ctx, r, user.ID, rec) {
				return
			}
			h.reconcileStickyStatus(ctx, host, sessionKey, streamKey)
			if _, err := w.Write([]byte(": ping\n\n")); err != nil {
				return
			}
			flusher.Flush()
		}
	}
}

// verifyStreamAccess rechecks session validity, platform access, maintenance and chat grant.
func (h *sessionsHandler) verifyStreamAccess(
	ctx context.Context, r *http.Request, userID string, rec chatstore.ChatRecord,
) bool {
	if ok, decided := h.recheckStreamInOneQuery(ctx, r, userID, rec); decided {
		return ok
	}
	ctx = authz.WithoutRoleMemo(ctx)
	if h.sessionUser != nil {
		u, ok := h.sessionUser(r)
		if !ok || u == nil || u.ID != userID {
			return false
		}
	}
	if !h.policy().HasAccess(ctx, userID) {
		return false
	}
	if h.maintenance != nil && h.maintenance.Check(ctx, userID) != nil {
		return false
	}
	fresh, ok, err := h.chatStore.ChatByRouteID(ctx, rec.ID)
	if err != nil || !ok {
		return false
	}
	g, err := h.access.ChatFresh(ctx, userID, fresh)
	return err == nil && g.Allowed()
}

// recheckStreamInOneQuery is verifyStreamAccess from one query's facts. decided is false when the
// stream has no session cookie to look up, and the caller runs each check on its own.
func (h *sessionsHandler) recheckStreamInOneQuery(
	ctx context.Context, r *http.Request, userID string, rec chatstore.ChatRecord,
) (ok, decided bool) {
	if h.streamAuth == nil {
		return false, false
	}
	tok, found := h.streamAuth.StreamToken(r)
	if !found {
		return false, false
	}
	f, err := h.chatStore.StreamRecheck(ctx, tok.Hash, tok.PrevValidSince, userID, rec.ID)
	if err != nil {
		slog.WarnContext(ctx, "chats: stream re-check failed; closing the stream", "chat", rec.ID, "error", err)
		return false, true
	}
	if f.Session == nil || f.Session.UserID != userID || !h.streamAuth.Live(auth.Session{
		Current: f.Session.Current, ExpiresAt: f.Session.ExpiresAt, ValidatedAt: f.Session.ValidatedAt, RotatedAt: f.Session.RotatedAt,
	}) {
		return false, true
	}
	pol := h.policy()
	if !pol.AccessOf(f.Viewer) || !f.ChatFound ||
		!h.maintenance.Admits(f.MaintenanceOn, pol.CanSubject(ctx, f.Viewer, moduleapi.PermManageMaintenance)) {
		return false, true
	}
	g, settled, err := h.access.StreamGrant(ctx, userID, f.Chat, f.Role,
		pol.CanSubject(ctx, f.Viewer, moduleapi.PermOpenAnyChat))
	if err == nil && !settled {
		g, err = h.access.ChatFresh(authz.WithoutRoleMemo(ctx), userID, f.Chat)
	}
	return err == nil && g.Allowed(), true
}

// reconcileStickyStatus clears a sticky hub status once the Vessel reports no turn in flight.
func (h *sessionsHandler) reconcileStickyStatus(ctx context.Context, host, sessionKey, streamKey string) {
	if host == "" || !h.chatHub.HasStatus(streamKey) {
		return
	}
	var v poseidonv1alpha1.Vessel
	if err := h.vessels.Get(ctx, client.ObjectKey{Namespace: h.namespace, Name: host}, &v); err != nil {
		if !kerrors.IsNotFound(err) {
			slog.DebugContext(ctx, "chats: sticky status reconcile failed", "vessel", host, "error", err)
			return
		}
		// A reaped vessel takes no more turns, so its line is definitively over.
	} else if chat, ok := v.ChatOfSession(sessionKey); ok && v.ChatTurnInFlight(chat) {
		h.refreshBootingLabel(streamKey, &v)
		return
	}
	h.chatHub.Publish(streamKey, chathub.StatusEvent(chathub.PhaseIdle, ""))
}

// seedSchedulingStatus shows a stuck pod's reason to a viewer whose replica
// never published the booting line, e.g. after a gateway restart.
func (h *sessionsHandler) seedSchedulingStatus(ctx context.Context, host, sessionKey, streamKey string) {
	if host == "" || h.chatHub == nil || h.chatHub.HasStatus(streamKey) {
		return
	}
	var v poseidonv1alpha1.Vessel
	if err := h.vessels.Get(ctx, client.ObjectKey{Namespace: h.namespace, Name: host}, &v); err != nil {
		return
	}
	if chat, ok := v.ChatOfSession(sessionKey); ok && v.Status.SchedulingIssue != nil && v.ChatTurnInFlight(chat) {
		h.chatHub.Publish(streamKey, chathub.StatusEvent(chathub.PhaseBooting, bootingLabel(v.Status.SchedulingIssue)))
	}
}

// refreshBootingLabel swaps the cold-start line for the scheduler's reason
// while the pod has no node, and back once it does.
func (h *sessionsHandler) refreshBootingLabel(streamKey string, v *poseidonv1alpha1.Vessel) {
	cur, ok := h.chatHub.Status(streamKey)
	if !ok || cur.Phase != chathub.PhaseBooting {
		return
	}
	if want := bootingLabel(v.Status.SchedulingIssue); cur.Label != want {
		h.chatHub.Publish(streamKey, chathub.StatusEvent(chathub.PhaseBooting, want))
	}
}

func bootingLabel(issue *poseidonv1alpha1.VesselSchedulingIssue) string {
	if issue == nil {
		return bootingLabelDefault
	}
	switch issue.Reason {
	case poseidonv1alpha1.SchedulingReasonVolumeZone:
		return "Waiting for a machine: the zone holding this session's disk is full. Your message is queued."
	case poseidonv1alpha1.SchedulingReasonCapacity:
		return "Waiting for a machine: the cluster is adding one. Your message is queued."
	case poseidonv1alpha1.SchedulingReasonGPU:
		return "Waiting for a GPU machine: none is free right now, so this can take a while. Your message is queued."
	default:
		return "Waiting for a machine: Kubernetes can't place this session yet. Your message is queued."
	}
}

// writeJSON writes v as a 200 JSON response.
func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(v)
}

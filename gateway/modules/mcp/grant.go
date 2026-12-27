package mcp

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/RapidataAI/poseidon-core/gateway/modules/mcp/mcpchanges"
	"github.com/RapidataAI/poseidon-core/gateway/modules/mcp/mcpgrant"
	"github.com/RapidataAI/poseidon-core/pkg/dumpapi"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
	"github.com/RapidataAI/poseidon-core/pkg/oauthgrant"
	"github.com/RapidataAI/poseidon-core/pkg/sharedpolicy"
)

// sessionHeader names the calling per-chat session; the MCP client sets it from $POSEIDON_SESSION_KEY.
const sessionHeader = "X-Poseidon-Session"

// The chat turn fields promptedBy reads, as core's chat store records them.
const (
	roleUser       = "user"
	originTerminal = "terminal"
)

const (
	maxMCPBody = 1 << 20
	// unknownNotifyEvery throttles "someone unidentified used your account" to one
	// DM per session: a terminal-driven session would otherwise ping per call.
	unknownNotifyEvery = 30 * time.Minute
)

// grantTokens is the slice of mcpgrant.Store the proxy uses.
type grantTokens interface {
	AccessToken(ctx context.Context, userID string) (string, error)
}

// changeHolder is the slice of mcpchanges.Store the proxy uses to park a write.
type changeHolder interface {
	Hold(ctx context.Context, in mcpchanges.Hold) (*mcpchanges.Set, int, int64, error)
}

// MCPGrantHandler proxies /agent/mcp/<provider> as the vessel owner, on a chat they authored only.
// Reads go through; writes are held as change sets (docs/design/packs-and-context.md).
type MCPGrantHandler struct {
	Provider mcpgrant.Provider
	Tokens   grantTokens
	// Authors decide whose account a session may use and who prompted a call; nil records none.
	Authors moduleapi.ChatAuthors
	HTTP    *http.Client
	// Tools classifies calls from the gateway's own tools/list; nil gives this handler its own.
	Tools *mcpgrant.ToolCache
	// Changes holds write calls; nil refuses them.
	Changes changeHolder
	// Notify DMs the account owner, by users.id. Nil disables notifications.
	Notify func(ctx context.Context, userID, text string) error
	// SessionURL names a vessel's session in the owner's DM; nil or "" names it by the vessel.
	SessionURL func(ctx context.Context, vessel string) string
	// Throttle is shared by every handler MCPProxy builds; nil gives this handler its own.
	Throttle *NotifyThrottle
	// Stage receives Drive downloads too large to return inline; nil forwards them.
	Stage dumpapi.Publisher
	// DriveAPI is the Drive REST base URL; "" is Google's.
	DriveAPI string
	// GmailAPI is the Gmail REST base URL; "" is Google's.
	GmailAPI string
	// SettingsURL is where the owner connects or reconnects the server.
	SettingsURL string

	own      NotifyThrottle
	ownTools mcpgrant.ToolCache
}

// NotifyThrottle remembers which "someone used your account" DMs went out recently.
type NotifyThrottle struct {
	mu       sync.Mutex
	notified map[string]time.Time
	now      func() time.Time
}

func (h *MCPGrantHandler) throttle() *NotifyThrottle {
	if h.Throttle != nil {
		return h.Throttle
	}
	return &h.own
}

func (h *MCPGrantHandler) tools() *mcpgrant.ToolCache {
	if h.Tools != nil {
		return h.Tools
	}
	return &h.ownTools
}

// promptedWindow matches propose.go and agentapi.maxRecentTurns so long turns still find the human prompt.
const promptedWindow = 100

type promptInfo struct {
	userID          string
	origin          string
	label           string
	prompt          string
	seq             int64
	identified      bool
	unproven        bool // a person named by email whose account nobody proved
	noChat          bool
	windowTruncated bool
	err             error
}

// allowedAnonymousOrigins are non-human relays with no sender email that still run on the owner's
// account; notifyUse decides which of their calls send a DM (never stakeholder or unknown external origins).
var allowedAnonymousOrigins = map[string]bool{
	"github": true,
	"vcs":    true,
	"parent": true,
	"child":  true,
	"peer":   true,
	"mcp":    true,
}

func (h *MCPGrantHandler) checkPromptedOwner(
	ctx context.Context, v moduleapi.Viewer, sessionKey, owner string,
) (promptInfo, string) {
	allowShared := v.SharedPolicy.Shared() && v.SharedPolicy.Allowed(sharedpolicy.MCPPrefix+h.Provider.Name)
	return checkPromptedOwnerFor(ctx, h.Authors, v.Vessel, sessionKey, owner, h.Provider.Title, allowShared)
}

func checkPromptedOwnerFor(
	ctx context.Context, authors moduleapi.ChatAuthors, vessel, sessionKey, owner, title string, allowShared bool,
) (promptInfo, string) {
	info := inspectPromptedBy(ctx, authors, vessel, sessionKey, promptedWindow)
	switch {
	case info.err != nil:
		return info, "could not verify who prompted this session"
	case info.windowTruncated:
		return info, "could not verify who prompted this session (latest user turn is outside recent history)"
	case sessionKey != "" && info.noChat:
		return info, "session key is not registered on this vessel"
	case info.unproven, info.identified && info.userID == "" && !allowedAnonymousOrigins[info.origin]:
		return info, title + " access requires a turn from its account owner; the latest came from " + info.label
	case info.origin == originTerminal:
		if allowShared {
			return info, ""
		}
		return info, title + " access requires a turn from its account owner; the latest came from " + info.label
	case info.identified && info.userID != "" && info.userID != owner:
		if allowShared && info.origin == "" {
			return info, ""
		}
		return info, title + " access requires a turn from its account owner; the latest came from " + info.label
	default:
		return info, ""
	}
}

func isDiscoveryMethod(method string) bool {
	if strings.HasPrefix(method, "notifications/") {
		return true
	}
	switch method {
	case "initialize", "ping", "tools/list", "tools/call":
		return true
	}
	return false
}

func hasNonDiscoveryMethod(reqs []mcpgrant.RPCRequest) bool {
	for _, req := range reqs {
		if !isDiscoveryMethod(req.Method) {
			return true
		}
	}
	return false
}

func (h *MCPGrantHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	v, ok := moduleapi.ViewerFromContext(ctx)
	if !ok || v.Vessel == "" {
		http.Error(w, "unauthenticated", http.StatusUnauthorized)
		return
	}
	if !v.SharedPolicy.Allowed(sharedpolicy.MCPPrefix + h.Provider.Name) {
		http.Error(w,
			"MCP server "+h.Provider.Name+" is disabled by this session's shared-vessel policy",
			http.StatusForbidden)
		return
	}
	sessionKey := strings.TrimSpace(r.Header.Get(sessionHeader))
	owner, _ := accountOwner(ctx, h.Authors, v, sessionKey)

	var body []byte
	if r.Method == http.MethodPost {
		var err error
		body, err = io.ReadAll(io.LimitReader(r.Body, maxMCPBody+1))
		if err != nil || len(body) > maxMCPBody {
			http.Error(w, "request body over 1 MiB; stage the file with /agent/dump?publish=true and pass its publishRef as "+
				stagedPlaces+" (skills/share-files)", http.StatusRequestEntityTooLarge)
			return
		}
	}

	token := ""
	var lapse *mcpgrant.Lapse
	if owner != "" {
		t, err := h.Tokens.AccessToken(ctx, owner)
		switch {
		case err == nil:
			token = t
		case errors.Is(err, mcpgrant.ErrNotConnected):
			lapse = oauthgrant.LapseOf(err)
		default:
			slog.ErrorContext(ctx, "mcp grant: token lookup failed", "provider", h.Provider.Name, "vessel", v.Vessel,
				"error", err)
			http.Error(w, h.Provider.Title+" credential unavailable", http.StatusBadGateway)
			return
		}
	}
	if token == "" {
		why := disconnectedText(h.Provider.Title, lapse, h.SettingsURL) + connectedMidTurn
		if owner == "" {
			why = "This chat is not its vessel owner's own, so it cannot use their " + h.Provider.Title + " account."
		}
		serveDisconnected(w, r, body, h.Provider, why)
		return
	}

	var in mcpgrant.Inspection
	switch r.Method {
	case http.MethodGet:
		if _, deny := h.checkPromptedOwner(ctx, v, sessionKey, owner); deny != "" {
			slog.WarnContext(ctx, "mcp grant: blocked non-owner GET stream",
				"provider", h.Provider.Name, "vessel", v.Vessel, "reason", deny)
			http.Error(w, deny, http.StatusMethodNotAllowed)
			return
		}
	case http.MethodDelete:
		if _, deny := h.checkPromptedOwner(ctx, v, sessionKey, owner); deny != "" {
			slog.WarnContext(ctx, "mcp grant: blocked non-owner DELETE",
				"provider", h.Provider.Name, "vessel", v.Vessel, "reason", deny)
			http.Error(w, deny, http.StatusForbidden)
			return
		}
	case http.MethodPost:
	default:
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if r.Method == http.MethodPost {
		var answered bool
		in, body, answered = h.preparePost(w, r, v, sessionKey, owner, token, body)
		if answered {
			return
		}
	}
	var sseGate func() error
	if r.Method == http.MethodGet {
		sseGate = func() error {
			// A stream opened while private cuts immediately if the vessel becomes shared mid-stream.
			if !v.SharedPolicy.Shared() && h.Authors != nil && owner != "" {
				if shared, err := h.Authors.SharedBeyondOwner(ctx, v.Vessel, owner); err != nil || shared {
					return errSSEAuthRevoked
				}
			}
			if _, deny := h.checkPromptedOwner(ctx, v, sessionKey, owner); deny != "" {
				return errSSEAuthRevoked
			}
			return nil
		}
	}
	h.forward(w, r, body, token, in.ListIDs, v.SharedPolicy.Shared(), sseGate)
}

func (h *MCPGrantHandler) preparePost(
	w http.ResponseWriter, r *http.Request, v moduleapi.Viewer, sessionKey, owner, token string, body []byte,
) (mcpgrant.Inspection, []byte, bool) {
	ctx := r.Context()
	in, err := mcpgrant.Inspect(body, h.Provider.AllowTool)
	if err != nil {
		writeRPC(w, mcpgrant.ErrorResponse(nil, -32700, "parse error"))
		return in, body, true
	}
	if len(in.Blocked) > 0 {
		slog.InfoContext(ctx, "mcp grant: tool outside tools.allow", "provider", h.Provider.Name, "vessel", v.Vessel,
			"tool", in.Blocked[0].Name)
		writeRefused(w, in, "tool "+in.Blocked[0].Name+" is not available on this "+h.Provider.Title+" connection")
		return in, body, true
	}
	var checked *promptInfo
	if hasNonDiscoveryMethod(in.Requests) {
		info, deny := h.checkPromptedOwner(ctx, v, sessionKey, owner)
		if deny != "" {
			slog.WarnContext(ctx, "mcp grant: blocked non-owner MCP method",
				"provider", h.Provider.Name, "vessel", v.Vessel, "reason", deny)
			writeRefused(w, in, deny)
			return in, body, true
		}
		checked = &info
	}
	if len(in.Calls) == 0 {
		return in, body, false
	}
	var info promptInfo
	if checked != nil {
		info = *checked
	} else {
		var deny string
		info, deny = h.checkPromptedOwner(ctx, v, sessionKey, owner)
		if deny != "" {
			slog.WarnContext(ctx, "mcp grant: blocked non-owner tool call",
				"provider", h.Provider.Name, "vessel", v.Vessel, "reason", deny)
			writeRefused(w, in, deny)
			return in, body, true
		}
	}
	if h.serveGmailAttachment(w, r, owner, token, in) {
		h.notifyUse(ctx, v, sessionKey, owner, in.Calls, &info)
		return in, body, true
	}
	if h.serveCalls(w, r, v, sessionKey, owner, token, in, &info) {
		return in, body, true
	}
	h.notifyUse(ctx, v, sessionKey, owner, in.Calls, &info)
	if h.serveDriveDownload(w, r, owner, token, in) || h.serveDriveCreate(w, r, owner, token, in) {
		return in, body, true
	}
	inlined, answered := h.inlineAttachments(w, r, owner, in)
	if answered {
		return in, body, true
	}
	if inlined != nil {
		body = inlined
	}
	return in, body, false
}

// serveCalls classifies every tools/call against the upstream's own tools/list and answers the
// request itself unless all of them are reads or unheld writes, which it leaves to forward.
func (h *MCPGrantHandler) serveCalls(w http.ResponseWriter, r *http.Request, v moduleapi.Viewer,
	sessionKey, owner, token string, in mcpgrant.Inspection, info *promptInfo) bool {
	ctx := r.Context()
	var writes []mcpgrant.ToolCall
	var titles []string
	for _, c := range in.Calls {
		tool, kind, err := h.classify(ctx, owner, token, c.Name)
		if err != nil {
			slog.WarnContext(ctx, "mcp grant: listing upstream tools failed", "provider", h.Provider.Name, "vessel", v.Vessel,
				"error", err)
			writeRefused(w, in, h.Provider.Title+" could not be asked which tools are read-only, so "+c.Name+
				" was not sent; try again")
			return true
		}
		switch kind {
		case mcpgrant.KindUnknown:
			writeRefused(w, in, "tool "+c.Name+" is not in "+h.Provider.Title+"'s tool list")
			return true
		case mcpgrant.KindWrite:
			if !v.SharedPolicy.Shared() && h.Provider.Unheld(c.Name) {
				continue
			}
			writes = append(writes, c)
			titles = append(titles, tool.Title)
		}
	}
	if len(writes) == 0 {
		return false
	}
	if in.Batch || len(in.Requests) > 1 {
		writeRefused(w, in, "a write tool call must be sent on its own, not in a batch")
		return true
	}
	if h.Changes == nil {
		writeRefused(w, in, "writes to "+h.Provider.Title+" need owner approval, which is unavailable in this deployment")
		return true
	}
	c := writes[0]
	set, seq, lapsed, err := h.Changes.Hold(ctx, mcpchanges.Hold{
		VesselName: v.Vessel, SessionKey: sessionKey, OwnerID: owner,
		ServerID: h.Provider.Name, ServerTitle: h.Provider.Title, MCPURL: h.Provider.MCPURL,
		Tool: c.Name, ToolTitle: titles[0], Arguments: string(c.Arguments)})
	if err != nil {
		slog.ErrorContext(ctx, "mcp grant: holding a write failed", "provider", h.Provider.Name, "vessel", v.Vessel,
			"error", err)
		writeRefused(w, in, "the write could not be held for approval, so nothing was sent")
		return true
	}
	slog.InfoContext(ctx, "mcp grant: write held", "provider", h.Provider.Name, "vessel", v.Vessel, "tool", c.Name,
		"changeSet", set.ID, "call", seq)
	writeResult(w, c.ID, heldText(h.Provider.Title, set, seq, lapsed), false)
	h.maybeNotifyWith(ctx, v.Vessel, sessionKey, owner, writes, true, info)
	return true
}

// classify decides from the upstream tools/list the gateway fetched itself, as the owner.
func (h *MCPGrantHandler) classify(ctx context.Context, owner, token, name string,
) (mcpgrant.Tool, mcpgrant.Kind, error) {
	key := h.Provider.Name + "|" + owner + "|" + h.Provider.MCPURL
	return h.tools().Classify(ctx, key, name, func(ctx context.Context) ([]mcpgrant.Tool, error) {
		client := h.HTTP
		if client == nil {
			client = http.DefaultClient
		}
		u := &mcpgrant.Upstream{URL: h.Provider.MCPURL, Token: token, HTTP: client, Title: h.Provider.Title}
		defer u.Close(ctx)
		if err := u.Initialize(ctx); err != nil {
			return nil, err
		}
		return u.ListTools(ctx)
	})
}

func heldText(title string, set *mcpchanges.Set, seq int, lapsed int64) string {
	var b strings.Builder
	if lapsed != 0 {
		fmt.Fprintf(&b, "Change set %d lapsed without a decision, so this call starts a new one. ", lapsed)
	}
	fmt.Fprintf(&b, "Held for the owner's approval as change set %d on %s (call %d of %d). Nothing has changed yet.\n\n",
		set.ID, title, seq, set.CallCount)
	b.WriteString("Further write calls from this chat join the same change set until the owner decides; " +
		"make every write the task needs first.\n")
	writeSetCommands(&b, set)
	b.WriteString("Then end your turn. You will be woken with the outcome: the result of every call if approved, " +
		"or the reason if rejected.")
	return b.String()
}

// writeSetCommands tells the holding session how to summarise or withdraw set.
func writeSetCommands(b *strings.Builder, set *mcpchanges.Set) {
	fmt.Fprintf(b, "Then attach one line saying what the whole set does:\n"+
		"  jq -n --arg s '<summary>' '{summary:$s}' | poseidon-api /agent/mcp/changes/%d/summary -X POST "+
		"-H 'Content-Type: application/json' --data-binary @-\n", set.ID)
	fmt.Fprintf(b, "Only if a held call turns out wrong or the task changed, withdraw the set instead:\n"+
		"  jq -n --arg r '<reason>' '{reason:$r}' | poseidon-api /agent/mcp/changes/%d/withdraw -X POST "+
		"-H 'Content-Type: application/json' --data-binary @-\n", set.ID)
}

// accountOwner is the vessel owner when the calling session's chat is theirs, else "": a chat
// someone else opened on this pod (an extra session) must not use the owner's account.
func accountOwner(
	ctx context.Context, authors moduleapi.ChatAuthors, v moduleapi.Viewer, sessionKey string,
) (string, error) {
	owner := strings.TrimSpace(v.VesselOwnerID)
	if owner == "" || authors == nil {
		return owner, nil
	}
	author, found, err := authors.Author(ctx, v.Vessel, sessionKey)
	if err != nil {
		slog.WarnContext(ctx, "mcp grant: chat author lookup failed", "vessel", v.Vessel, "error", err)
		return "", err
	}
	if found {
		if !v.SharedPolicy.Shared() && strings.TrimSpace(author) != owner {
			return "", nil
		}
		return owner, nil
	}
	// A non-empty session key must resolve to a hosted chat; fail closed on forged/unregistered keys.
	if sessionKey != "" {
		return "", nil
	}
	return owner, nil
}

// promptedBy names who sent the latest human turn in the calling chat: their users.id, or a label when
// there is none. identified is false for a turn typed into the terminal or a session with no chat.
func (h *MCPGrantHandler) promptedBy(ctx context.Context, vessel, sessionKey string) (
	userID, label, prompt string, seq int64, identified bool,
) {
	return promptedBy(ctx, h.Authors, vessel, sessionKey, promptedWindow)
}

func promptedBy(ctx context.Context, authors moduleapi.ChatAuthors, vessel, sessionKey string, window int) (
	userID, label, prompt string, seq int64, identified bool,
) {
	info := inspectPromptedBy(ctx, authors, vessel, sessionKey, window)
	return info.userID, info.label, info.prompt, info.seq, info.identified
}

func inspectPromptedBy(
	ctx context.Context, authors moduleapi.ChatAuthors, vessel, sessionKey string, window int,
) promptInfo {
	if authors == nil {
		return promptInfo{label: "an unrecorded session"}
	}
	msgs, err := authors.Recent(ctx, vessel, sessionKey, window)
	switch {
	case errors.Is(err, moduleapi.ErrNoChat):
		return promptInfo{label: "a session with no chat record", noChat: true}
	case err != nil:
		return promptInfo{label: "an unreadable chat", err: err}
	}
	for _, m := range slices.Backward(msgs) {
		if m.Role != roleUser {
			continue
		}
		authorID := strings.TrimSpace(m.AuthorID)
		switch {
		case authorID != "" && m.Origin == "":
			return promptInfo{
				userID: authorID, origin: m.Origin, label: cmp.Or(strings.TrimSpace(m.AuthorEmail), authorID),
				prompt: m.Text, seq: m.Seq, identified: true,
			}
		case m.Origin == originTerminal:
			return promptInfo{
				origin: m.Origin, label: "someone typing in the session terminal (sender not recorded)",
				prompt: m.Text, seq: m.Seq,
			}
		case authorID != "" || strings.TrimSpace(m.SenderEmail) != "" || strings.TrimSpace(m.SenderID) != "":
			senderID := strings.TrimSpace(m.SenderID)
			return promptInfo{
				userID: cmp.Or(authorID, senderID), origin: m.Origin,
				unproven: authorID == "" && senderID == "",
				label: cmp.Or(strings.TrimSpace(m.SenderEmail), strings.TrimSpace(m.Sender), senderID, authorID) +
					" (" + m.Origin + ")",
				prompt: m.Text, seq: m.Seq, identified: true,
			}
		default:
			return promptInfo{
				origin: m.Origin, label: strings.TrimSpace(m.Sender + " (" + m.Origin + ")"),
				prompt: m.Text, seq: m.Seq, identified: true,
			}
		}
	}
	if len(msgs) >= window && window > 0 {
		return promptInfo{label: "a chat whose latest user turn fell outside the history window", windowTruncated: true}
	}
	return promptInfo{label: "a session with no recorded prompt"}
}

// ownRelays are the origins of a message from another vessel of the same owner.
var ownRelays = map[string]bool{"parent": true, "child": true, "peer": true}

// notifyUse tells the owner about forwarded calls, except reads that another private chat of theirs asked for.
// A relay from a shared chat makes the receiving vessel shared, so SharedPolicy covers the sender too.
func (h *MCPGrantHandler) notifyUse(ctx context.Context, v moduleapi.Viewer, sessionKey, owner string,
	calls []mcpgrant.ToolCall, info *promptInfo,
) {
	unheldWrite := slices.ContainsFunc(calls, func(c mcpgrant.ToolCall) bool { return h.Provider.Unheld(c.Name) })
	if ownRelays[info.origin] && !v.SharedPolicy.Shared() && !unheldWrite {
		return
	}
	h.maybeNotifyWith(ctx, v.Vessel, sessionKey, owner, calls, false, info)
}

// maybeNotifyWith keeps the request's values (the authenticated vessel) but not its cancellation.
func (h *MCPGrantHandler) maybeNotifyWith(reqCtx context.Context, vessel, sessionKey, owner string,
	calls []mcpgrant.ToolCall, write bool, precomputed *promptInfo,
) {
	if h.Notify == nil {
		return
	}
	var cached promptInfo
	hasCached := precomputed != nil
	if hasCached {
		cached = *precomputed
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(reqCtx), 20*time.Second)
		defer cancel()
		info := cached
		if !hasCached {
			info = inspectPromptedBy(ctx, h.Authors, vessel, sessionKey, promptedWindow)
		}
		if info.identified && info.userID == owner {
			return
		}
		key := fmt.Sprintf("%s|%s|%d|%t", vessel, sessionKey, info.seq, write)
		ttl := 24 * time.Hour
		if !info.identified {
			key = fmt.Sprintf("%s|%s|unknown|%t", vessel, sessionKey, write)
			ttl = unknownNotifyEvery
		}
		if !h.claimNotify(key, ttl) {
			return
		}
		session := vessel
		if h.SessionURL != nil {
			if u := h.SessionURL(ctx, vessel); u != "" {
				session = u
			}
		}
		msg := grantNotifyText(h.Provider.Title, session, info.label, info.prompt, calls, write)
		if err := h.Notify(ctx, owner, msg); err != nil {
			slog.WarnContext(ctx, "mcp grant: owner notification failed", "provider", h.Provider.Name, "vessel", vessel,
				"error", err)
		}
	}()
}

// claimNotify reports whether key has not been notified within ttl, recording
// it if so. Per replica, so a rare duplicate DM is possible and harmless.
func (h *MCPGrantHandler) claimNotify(key string, ttl time.Duration) bool {
	t := h.throttle()
	t.mu.Lock()
	defer t.mu.Unlock()
	now := time.Now()
	if t.now != nil {
		now = t.now()
	}
	if t.notified == nil {
		t.notified = map[string]time.Time{}
	}
	for k, at := range t.notified {
		if now.Sub(at) > 24*time.Hour {
			delete(t.notified, k)
		}
	}
	if at, ok := t.notified[key]; ok && now.Sub(at) < ttl {
		return false
	}
	t.notified[key] = now
	return true
}

func grantNotifyText(title, session, who, prompt string, calls []mcpgrant.ToolCall, write bool) string {
	var b strings.Builder
	if write {
		fmt.Fprintf(&b, "*%s:* a Poseidon session asked to change your account, prompted by %s. "+
			"Nothing changes unless you approve it in the session's chat.\n", title, who)
	} else {
		fmt.Fprintf(&b, "*%s:* a Poseidon session used your account, prompted by %s.\n", title, who)
	}
	fmt.Fprintf(&b, "Session: %s\n", session)
	for _, c := range calls {
		fmt.Fprintf(&b, "Tool: `%s` %s\n", c.Name, truncate(string(c.Arguments), 300))
	}
	if p := strings.TrimSpace(prompt); p != "" {
		fmt.Fprintf(&b, "Prompt: %s\n", truncate(p, 300))
	}
	b.WriteString("Disconnect any time in Poseidon Settings → MCP servers.")
	return b.String()
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}

// forwardedRequestHeaders are the Streamable HTTP headers a client sends that
// the upstream needs; everything else, the vessel bearer above all, stays here.
var forwardedRequestHeaders = []string{
	"Content-Type", "Accept", "Mcp-Session-Id", "Mcp-Protocol-Version", "Last-Event-ID",
}

var errSSEAuthRevoked = errors.New("mcp grant: sse authorization revoked")

type gatedSSEWriter struct {
	w     io.Writer
	allow func() error
}

func (g *gatedSSEWriter) Write(p []byte) (int, error) {
	if err := g.allow(); err != nil {
		return 0, err
	}
	return g.w.Write(p)
}

func (h *MCPGrantHandler) forward(w http.ResponseWriter, r *http.Request, body []byte, token string,
	listIDs map[string]bool, shared bool, sseGate func() error,
) {
	ctx := r.Context()
	req, err := http.NewRequestWithContext(ctx, r.Method, h.Provider.MCPURL, bytes.NewReader(body))
	if err != nil {
		http.Error(w, "bad upstream request", http.StatusInternalServerError)
		return
	}
	for _, k := range forwardedRequestHeaders {
		if val := r.Header.Get(k); val != "" {
			req.Header.Set(k, val)
		}
	}
	req.Header.Set("Authorization", "Bearer "+token)
	client := h.HTTP
	if client == nil {
		client = http.DefaultClient
	}
	resp, err := client.Do(req)
	if err != nil {
		slog.WarnContext(ctx, "mcp grant: upstream request failed", "provider", h.Provider.Name, "error", err)
		http.Error(w, h.Provider.Title+" unreachable", http.StatusBadGateway)
		return
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusUnauthorized {
		// Passing a 401 through would send the MCP client hunting for an OAuth
		// flow on this endpoint, which has none.
		http.Error(w, h.Provider.Title+" rejected the stored grant, so it was revoked or lapsed; the owner reconnects at "+
			cmp.Or(h.SettingsURL, "Poseidon Settings"), http.StatusBadGateway)
		return
	}
	if resp.StatusCode == http.StatusForbidden {
		raw, err := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
		if err != nil {
			http.Error(w, "upstream read failed", http.StatusBadGateway)
			return
		}
		if mcpgrant.InsufficientScope(resp.StatusCode, resp.Header, raw) {
			http.Error(w, mcpgrant.ScopeError(h.Provider.Title).Error(), http.StatusBadGateway)
			return
		}
		resp.Body = io.NopCloser(bytes.NewReader(raw))
	}
	for _, k := range []string{"Content-Type", "Mcp-Session-Id", "Cache-Control"} {
		if val := resp.Header.Get(k); val != "" {
			w.Header().Set(k, val)
		}
	}
	ct := resp.Header.Get("Content-Type")
	flusher, _ := w.(http.Flusher)
	flush := func() {
		if flusher != nil {
			flusher.Flush()
		}
	}
	unheld := h.Provider.Unheld
	if shared {
		unheld = func(string) bool { return false }
	}
	switch {
	case len(listIDs) > 0 && strings.HasPrefix(ct, "application/json"):
		raw, err := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
		if err != nil {
			http.Error(w, "upstream read failed", http.StatusBadGateway)
			return
		}
		out := mcpgrant.FilterJSONBody(raw, listIDs, h.Provider.AllowTool, unheld, h.listedExtras())
		w.Header().Del("Content-Length")
		w.WriteHeader(resp.StatusCode)
		_, _ = w.Write(out)
	case strings.HasPrefix(ct, "text/event-stream"):
		w.WriteHeader(resp.StatusCode)
		flush()
		var dst io.Writer = w
		if sseGate != nil {
			dst = &gatedSSEWriter{w: w, allow: sseGate}
		}
		_ = mcpgrant.FilterSSE(resp.Body, dst, listIDs, h.Provider.AllowTool, unheld, h.listedExtras(), flush)
	default:
		w.WriteHeader(resp.StatusCode)
		_, _ = io.Copy(w, resp.Body)
	}
}

func writeRPC(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}

// writeRefused answers every request in the body with msg; nothing is forwarded.
func writeRefused(w http.ResponseWriter, in mcpgrant.Inspection, msg string) {
	if !in.Batch {
		var id json.RawMessage
		if len(in.Requests) > 0 {
			id = in.Requests[0].ID
		}
		writeRPC(w, mcpgrant.ErrorResponse(id, -32601, msg))
		return
	}
	out := make([]any, 0, len(in.Requests))
	for _, req := range in.Requests {
		if len(req.ID) > 0 {
			out = append(out, mcpgrant.ErrorResponse(req.ID, -32601, msg))
		}
	}
	writeRPC(w, out)
}

// connectedMidTurn is served at launch, the only time an agent reads a server's instructions. The restart is
// poseidon-env-hook.sh's, which skips it while background tasks run.
const connectedMidTurn = " If they connect while you are working, end your turn with no background tasks running: " +
	"the session then restarts with the tools."

// disconnectedText tells the agent why the owner's account is absent, so it can tell them what to do.
func disconnectedText(title string, lapse *mcpgrant.Lapse, settingsURL string) string {
	where := cmp.Or(settingsURL, "Poseidon Settings")
	when := func() string {
		if lapse.At == nil {
			return ""
		}
		return " on " + lapse.At.UTC().Format("2006-01-02 15:04 UTC")
	}
	switch {
	case lapse == nil:
		return "No " + title + " account was ever connected for this session's owner. They connect one at " + where + "."
	case lapse.Reason == oauthgrant.LapseMoved:
		return "This session's owner connected " + title + when() + ", but the server's address in their packs " +
			"changed since (" + lapse.Detail + "), so that grant is not sent to it. They reconnect at " + where + "."
	case lapse.Reason == oauthgrant.LapseExpired:
		return "This session's owner's " + title + " grant expired" + when() + " and cannot renew (" + lapse.Detail +
			"). They reconnect at " + where + "."
	case lapse.Reason == oauthgrant.LapseRevoked:
		return "This session's owner's " + title + " grant was revoked: renewing it failed" + when() + " (" + lapse.Detail +
			"). They reconnect at " + where + "."
	default:
		return "This session's owner's " + title + " grant expired or was revoked: renewing it failed" + when() + " (" +
			lapse.Detail + "). They reconnect at " + where + "."
	}
}

// serveDisconnected answers as a valid MCP server with no tools whose instructions say why, so
// every vessel can carry the server entry and only a connected owner sees tools.
func serveDisconnected(w http.ResponseWriter, r *http.Request, body []byte, p mcpgrant.Provider, why string) {
	switch r.Method {
	case http.MethodPost:
	case http.MethodDelete:
		w.WriteHeader(http.StatusOK)
		return
	default:
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	in, err := mcpgrant.Inspect(body, p.AllowTool)
	if err != nil {
		writeRPC(w, mcpgrant.ErrorResponse(nil, -32700, "parse error"))
		return
	}
	var out []any
	for _, req := range in.Requests {
		if len(req.ID) == 0 {
			continue
		}
		switch req.Method {
		case "initialize":
			var init struct {
				ProtocolVersion string `json:"protocolVersion"`
			}
			_ = json.Unmarshal(req.Params, &init)
			if init.ProtocolVersion == "" {
				init.ProtocolVersion = "2025-06-18"
			}
			out = append(out, map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": map[string]any{
				"protocolVersion": init.ProtocolVersion,
				"capabilities":    map[string]any{"tools": map[string]any{}},
				"serverInfo":      map[string]any{"name": p.Name + " (not connected)", "version": "0"},
				"instructions":    why,
			}})
		case "tools/list":
			out = append(out, map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": map[string]any{"tools": []any{}}})
		case "ping":
			out = append(out, map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": map[string]any{}})
		default:
			out = append(out, mcpgrant.ErrorResponse(req.ID, -32601, why))
		}
	}
	if len(out) == 0 {
		w.WriteHeader(http.StatusAccepted)
		return
	}
	if !in.Batch {
		writeRPC(w, out[0])
		return
	}
	writeRPC(w, out)
}

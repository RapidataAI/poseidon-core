package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"

	"github.com/RapidataAI/poseidon-core/gateway/modules/mcp/mcpchanges"
	"github.com/RapidataAI/poseidon-core/gateway/modules/mcp/mcpgrant"
	"github.com/RapidataAI/poseidon-core/pkg/dumpapi"
	"github.com/RapidataAI/poseidon-core/pkg/mcpspec"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
	"github.com/RapidataAI/poseidon-core/pkg/sharedpolicy"
)

const maxChangeSummary = 300

type heldChangeSets interface {
	Get(ctx context.Context, id int64) (*mcpchanges.Set, error)
	SetSummary(ctx context.Context, id int64, vessel, sessionKey, summary string) (*mcpchanges.Set, error)
}

type changeWithdrawals interface {
	Withdraw(ctx context.Context, id int64, vessel, sessionKey, reason string) (*mcpchanges.Set, error)
}

// MCPAgentChanges is the holding session's side of a change set: GET /agent/mcp/changes/{id} reads it
// with each call's full result, POST …/summary sets the card's one line, …/withdraw retires it undecided.
type MCPAgentChanges struct {
	Store   heldChangeSets
	Decider changeWithdrawals
	Authors moduleapi.ChatAuthors
}

func (h *MCPAgentChanges) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	v, ok := moduleapi.ViewerFromContext(ctx)
	if !ok || v.Vessel == "" {
		http.Error(w, "unauthenticated", http.StatusUnauthorized)
		return
	}
	sessionKey := strings.TrimSpace(r.Header.Get(sessionHeader))
	rest, verb, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/agent/mcp/changes/"), "/")
	id, err := strconv.ParseInt(rest, 10, 64)
	isGet := r.Method == http.MethodGet && verb == "" && err == nil && id > 0
	isPost := r.Method == http.MethodPost && (verb == "summary" || verb == "withdraw") && err == nil && id > 0
	if !isGet && !isPost {
		http.Error(w, "want GET /agent/mcp/changes/{id}, or POST …/summary or …/withdraw", http.StatusNotFound)
		return
	}
	ownedSet, ok := h.authorizeOwnedSet(w, ctx, v, sessionKey, id, rest, isGet)
	if !ok {
		return
	}
	if isGet {
		writeSet(w, ownedSet)
		return
	}
	var req struct {
		Summary string `json:"summary"`
		Reason  string `json:"reason"`
	}
	err = json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10)).Decode(&req)
	if err != nil && (verb == "summary" || !errors.Is(err, io.EOF)) {
		http.Error(w, "want {\"summary\": \"…\"} or {\"reason\": \"…\"}", http.StatusBadRequest)
		return
	}
	var set *mcpchanges.Set
	if verb == "withdraw" {
		set, err = h.Decider.Withdraw(r.Context(), id, v.Vessel, sessionKey, clipLine(req.Reason))
	} else {
		summary := clipLine(req.Summary)
		if summary == "" {
			http.Error(w, "summary is empty", http.StatusBadRequest)
			return
		}
		set, err = h.Store.SetSummary(r.Context(), id, v.Vessel, sessionKey, summary)
	}
	switch {
	case errors.Is(err, mcpchanges.ErrNotFound):
		http.Error(w, "no pending change set "+rest+" in this session", http.StatusNotFound)
		return
	case err != nil:
		http.Error(w, "failed to "+verb+" the change set", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"id": set.ID, "summary": set.Summary, "state": set.State})
}

// authorizeOwnedSet loads set id, checks vessel/session ownership before per-server policy (so
// foreign ids stay 404), enforces shared-vessel rules, and checks prompted authorship.
func (h *MCPAgentChanges) authorizeOwnedSet(
	w http.ResponseWriter, ctx context.Context, v moduleapi.Viewer, sessionKey string, id int64, rest string, isGet bool,
) (*mcpchanges.Set, bool) {
	ownedSet, err := h.Store.Get(ctx, id)
	if err == nil && (ownedSet.VesselName != v.Vessel || ownedSet.SessionKey != sessionKey) {
		err = mcpchanges.ErrNotFound
	}
	switch {
	case errors.Is(err, mcpchanges.ErrNotFound):
		if isGet {
			http.Error(w, fmt.Sprintf("no change set %d held by this chat", id), http.StatusNotFound)
		} else {
			http.Error(w, "no pending change set "+rest+" in this session", http.StatusNotFound)
		}
		return nil, false
	case err != nil:
		http.Error(w, "failed to read the change set", http.StatusInternalServerError)
		return nil, false
	}
	if v.SharedPolicy.Shared() && ownedSet.ProposedBy != "" {
		http.Error(w, "delegated MCP change proposals are disabled in shared sessions", http.StatusForbidden)
		return nil, false
	}
	if !v.SharedPolicy.Allowed(sharedpolicy.MCPPrefix + ownedSet.ServerID) {
		http.Error(w,
			"MCP server "+ownedSet.ServerID+" is disabled by this session's shared-vessel policy",
			http.StatusForbidden)
		return nil, false
	}
	if h.Authors == nil {
		return ownedSet, true
	}
	owner, err := accountOwner(ctx, h.Authors, v, sessionKey)
	if err != nil {
		http.Error(w, "chat author lookup failed", http.StatusBadGateway)
		return nil, false
	}
	if owner == "" {
		http.Error(w, "only a chat its vessel's owner opened can access change sets", http.StatusForbidden)
		return nil, false
	}
	if _, deny := checkPromptedOwnerFor(
		ctx, h.Authors, v.Vessel, sessionKey, owner, "MCP", v.SharedPolicy.Shared(),
	); deny != "" {
		http.Error(w, deny, http.StatusForbidden)
		return nil, false
	}
	return ownedSet, true
}

// writeSet answers the holding session with its set. A proposer's session reads what was sent and
// whether it failed, never what the owner's account answered.
func writeSet(w http.ResponseWriter, set *mcpchanges.Set) {
	type call struct {
		Tool    string  `json:"tool"`
		Sent    bool    `json:"sent"`
		IsError bool    `json:"isError,omitempty"`
		Result  *string `json:"result,omitempty"`
	}
	calls := make([]call, len(set.Calls))
	for i, c := range set.Calls {
		calls[i] = call{Tool: c.Tool, Sent: c.Result != nil, IsError: c.IsError}
		if c.Result != nil && set.ProposedBy == "" {
			text := mcpchanges.ResultText(*c.Result)
			calls[i].Result = &text
		}
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"id": set.ID, "server": set.Title(), "summary": set.Summary,
		"state": set.State, "calls": calls})
}

func clipLine(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	if len(s) > maxChangeSummary {
		s = strings.ToValidUTF8(s[:maxChangeSummary], "")
	}
	return s
}

// MCPChangeExecutor opens a held set's server as its owner: the server comes from the holding vessel's
// pinned packs (a proposal's from its owner's), and must still name the url the calls were held against.
type MCPChangeExecutor struct {
	Servers moduleapi.PackMCPIndex
	Grants  *mcpgrant.Registry
	HTTP    *http.Client
	// Publish turns publishRefs into public links as each call is sent; nil sends every call as held.
	Publish dumpapi.Publisher
	// DriveAPI is the Drive REST base URL; "" is Google's.
	DriveAPI string
}

func (e *MCPChangeExecutor) driveBase() string {
	if e.DriveAPI != "" {
		return e.DriveAPI
	}
	return driveAPIBase
}

func (e *MCPChangeExecutor) Open(ctx context.Context, set *mcpchanges.Set) (mcpchanges.Sender, error) {
	var last map[string]int
	if e.Publish != nil {
		var err error
		if last, err = checkStaged(ctx, e.Publish, set); err != nil {
			return nil, err
		}
	}
	servers, err := e.serversOf(ctx, set)
	if err != nil {
		return nil, err
	}
	s, ok := servers[set.ServerID]
	if !ok || s.Auth != mcpspec.AuthOAuth || s.URL != set.MCPURL {
		return nil, fmt.Errorf("the packs no longer serve %s at %s", set.ServerID, set.MCPURL)
	}
	prov, err := e.Grants.Provider(ctx, s)
	if err != nil {
		return nil, err
	}
	token, err := e.Grants.Store(e.Grants.Client(prov)).AccessToken(ctx, set.OwnerID)
	if err != nil {
		return nil, err
	}
	u := &mcpgrant.Upstream{URL: prov.MCPURL, Token: token, HTTP: e.HTTP, Title: prov.Title}
	if err := u.Initialize(ctx); err != nil {
		return nil, err
	}
	var sender mcpchanges.Sender = upstreamSender{u}
	var drive *driveAPI
	if isDrive(prov.MCPURL) {
		drive = &driveAPI{Base: e.driveBase(), HTTP: e.HTTP, Token: token, Title: prov.Title}
		sender = driveSender{Sender: sender, drive: drive}
	}
	if len(last) == 0 {
		return sender, nil
	}
	return &publishingSender{Sender: sender, pub: e.Publish, owner: set.OwnerID, mcpURL: prov.MCPURL, last: last,
		drive: drive}, nil
}

// serversOf reads a proposal's server from its owner's packs, whose grant sends it, and the owner's
// own set's from the holding vessel's.
func (e *MCPChangeExecutor) serversOf(ctx context.Context, set *mcpchanges.Set) (map[string]mcpspec.Server, error) {
	if set.ProposedBy != "" {
		return e.Servers.ForUser(ctx, set.OwnerID)
	}
	servers, ok, err := e.Servers.ForVessel(ctx, set.VesselName)
	if err == nil && !ok {
		err = fmt.Errorf("session %s no longer exists", set.VesselName)
	}
	return servers, err
}

type upstreamSender struct{ u *mcpgrant.Upstream }

func (s upstreamSender) Call(ctx context.Context, tool string, args json.RawMessage) (json.RawMessage, error) {
	return s.u.CallTool(ctx, tool, args)
}

func (s upstreamSender) Close(ctx context.Context) { s.u.Close(ctx) }

// maxNoteTools caps how many tool names a change-set note lists.
const maxNoteTools = 5

// The chat note kinds of a decided change set; they persist in chat history, so never rename one.
const (
	ActionMCPApplied   = "mcp.applied"
	ActionMCPFailed    = "mcp.failed"
	ActionMCPRejected  = "mcp.rejected"
	ActionMCPExpired   = "mcp.expired"
	ActionMCPWithdrawn = "mcp.withdrawn"
)

// MCPChangeNotes posts a decided change set into the chat that held it. Only the server, tools and
// decider go in the note: the chat may be shared, while arguments and results are the owner's.
type MCPChangeNotes struct {
	Chats moduleapi.ChatPoint
}

func (n *MCPChangeNotes) RecordDecision(ctx context.Context, set *mcpchanges.Set) {
	text, kind := mcpChangeNote(set)
	n.Chats.Note(ctx, moduleapi.ChatRef{Vessel: set.VesselName, SessionKey: set.SessionKey}, text,
		moduleapi.ChatAction{Kind: kind, Ref: strconv.FormatInt(set.ID, 10)})
}

func mcpChangeNote(s *mcpchanges.Set) (string, string) {
	subject := fmt.Sprintf("**%s** change set #%d", s.Title(), s.ID)
	switch s.State {
	case mcpchanges.StateExecuted:
		return fmt.Sprintf("%s applied, approved by %s\n\n%s", subject, s.DecidedBy, noteTools(s.Calls)), ActionMCPApplied
	case mcpchanges.StateRejected:
		text := fmt.Sprintf("%s rejected by %s. Nothing was changed.", subject, s.DecidedBy)
		if r := strings.Join(strings.Fields(s.RejectReason), " "); r != "" {
			text += "\n\n> " + r
		}
		return text, ActionMCPRejected
	case mcpchanges.StateExpired:
		return subject + " expired without a decision. Nothing was changed.", ActionMCPExpired
	case mcpchanges.StateWithdrawn:
		text := subject + " withdrawn by the session before a decision. Nothing was changed."
		if r := strings.Join(strings.Fields(s.RejectReason), " "); r != "" {
			text += "\n\n> " + r
		}
		return text, ActionMCPWithdrawn
	}
	sent := 0
	for _, c := range s.Calls {
		if c.Result != nil && !c.IsError {
			sent++
		}
	}
	return fmt.Sprintf("%s failed after approval by %s: %d of %d call(s) applied\n\n%s",
		subject, s.DecidedBy, sent, len(s.Calls), noteTools(s.Calls)), ActionMCPFailed
}

// noteTools lists each call's tool once, marking the ones that failed or were never sent.
func noteTools(calls []mcpchanges.Call) string {
	var out []string
	seen := map[string]bool{}
	for _, c := range calls {
		name := "`" + c.Tool + "`"
		switch {
		case c.Result == nil:
			name += " (not sent)"
		case c.IsError:
			name += " (failed)"
		}
		if seen[name] {
			continue
		}
		seen[name] = true
		out = append(out, name)
	}
	if len(out) > maxNoteTools {
		out = append(out[:maxNoteTools], fmt.Sprintf("and %d more", len(out)-maxNoteTools))
	}
	return strings.Join(out, " · ")
}

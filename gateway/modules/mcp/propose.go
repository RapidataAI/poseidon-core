package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/RapidataAI/poseidon-core/gateway/modules/mcp/mcpchanges"
	"github.com/RapidataAI/poseidon-core/gateway/modules/mcp/mcpgrant"
	"github.com/RapidataAI/poseidon-core/pkg/dumpapi"
	"github.com/RapidataAI/poseidon-core/pkg/mcpspec"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
)

// maxPendingProposals caps one proposer's undecided sets in one person's Inbox.
const maxPendingProposals = 5

// proposalStore is the slice of mcpchanges.Store a proposal needs.
type proposalStore interface {
	changeHolder
	Delegated(ctx context.Context, target, proposer, server string) (bool, error)
	OtherPendingProposals(ctx context.Context, in mcpchanges.Hold) (int, error)
}

// MCPProposals serves POST /agent/mcp/changes/propose: a session holds a write call for someone
// else's connected account, who approves it on their own page. Only a person who delegated the
// server to the chat's author receives one, and the call runs on their grant alone.
type MCPProposals struct {
	Servers moduleapi.PackMCPIndex
	Grants  *mcpgrant.Registry
	Authors moduleapi.ChatAuthors
	HTTP    *http.Client
	Changes proposalStore
	People  moduleapi.Users
	// Notify DMs the person a proposal waits on, by users.id; nil sends nothing.
	Notify func(ctx context.Context, userID, text string) error
	// DashboardURL prefixes the change set's page in that DM.
	DashboardURL string
	// Stage refuses staged files: a proposal may not carry the proposer's dump into another account.
	Stage dumpapi.Publisher

	tools mcpgrant.ToolCache
	// tokens overrides the registry's grant store in tests.
	tokens func(prov mcpgrant.Provider) grantTokens
}

type proposeRequest struct {
	Target    string          `json:"target"`
	Server    string          `json:"server"`
	Tool      string          `json:"tool"`
	Arguments json.RawMessage `json:"arguments"`
}

func (p *MCPProposals) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	v, ok := moduleapi.ViewerFromContext(ctx)
	if !ok || v.Vessel == "" {
		http.Error(w, "unauthenticated", http.StatusUnauthorized)
		return
	}
	if r.Method != http.MethodPost {
		http.Error(w, "want POST /agent/mcp/changes/propose", http.StatusMethodNotAllowed)
		return
	}
	if v.SharedPolicy.Shared() {
		http.Error(w, "proposing MCP changes for another person is disabled in shared sessions", http.StatusForbidden)
		return
	}
	sessionKey := strings.TrimSpace(r.Header.Get(sessionHeader))
	proposer, err := accountOwner(ctx, p.Authors, v, sessionKey)
	if err != nil {
		http.Error(w, "chat author lookup failed", http.StatusBadGateway)
		return
	}
	if proposer == "" {
		http.Error(w, "only a chat its vessel's owner opened can propose changes", http.StatusForbidden)
		return
	}
	prompter, label, _, _, identified := promptedBy(ctx, p.Authors, v.Vessel, sessionKey, 100)
	if !identified || prompter != proposer {
		http.Error(w, "a proposal must follow a turn the vessel's owner sent; the latest came from "+label,
			http.StatusForbidden)
		return
	}

	var req proposeRequest
	body, err := io.ReadAll(io.LimitReader(r.Body, maxMCPBody+1))
	if err == nil && len(body) > maxMCPBody {
		err = errors.New("over 1 MiB")
	}
	if err == nil {
		err = json.Unmarshal(body, &req)
	}
	target := moduleapi.NormalizeEmail(req.Target)
	if err != nil || target == "" || req.Server == "" || req.Tool == "" || !jsonObject(req.Arguments) {
		http.Error(w, `want {"target": "<email>", "server": "<id>", "tool": "<name>", "arguments": {…}}`,
			http.StatusBadRequest)
		return
	}
	person, found, err := p.People.Lookup(ctx, target)
	if err != nil {
		http.Error(w, "person lookup failed", http.StatusBadGateway)
		return
	}
	if !found {
		http.Error(w, target+" has never signed in to Poseidon", http.StatusNotFound)
		return
	}
	if person.ID == proposer {
		http.Error(w, "that is your own account: call the tool directly", http.StatusBadRequest)
		return
	}
	targetID := person.ID

	allowed, err := p.Changes.Delegated(ctx, targetID, proposer, req.Server)
	if err != nil {
		http.Error(w, "delegation lookup failed", http.StatusInternalServerError)
		return
	}
	if !allowed {
		http.Error(w, fmt.Sprintf("%s has not let you propose changes to %s; they can add you in Poseidon Settings → MCP "+
			"servers", target, req.Server), http.StatusForbidden)
		return
	}

	prov, token, status, msg := p.targetConnection(ctx, targetID, target, req.Server)
	if status != 0 {
		http.Error(w, msg, status)
		return
	}
	toolTitle, status, msg := p.checkTool(ctx, prov, targetID, target, token, req.Tool, req.Arguments)
	if status != 0 {
		http.Error(w, msg, status)
		return
	}

	hold := mcpchanges.Hold{VesselName: v.Vessel, SessionKey: sessionKey, OwnerID: targetID, ProposedBy: proposer,
		ServerID: prov.Name, ServerTitle: prov.Title, MCPURL: prov.MCPURL, Tool: req.Tool, ToolTitle: toolTitle,
		Arguments: string(req.Arguments)}
	if n, err := p.Changes.OtherPendingProposals(ctx, hold); err != nil {
		http.Error(w, "proposal count failed", http.StatusInternalServerError)
		return
	} else if n >= maxPendingProposals {
		http.Error(w, fmt.Sprintf("%d of your proposals already wait on %s; let them decide first", n, target),
			http.StatusTooManyRequests)
		return
	}
	set, seq, lapsed, err := p.Changes.Hold(ctx, hold)
	if err != nil {
		slog.ErrorContext(ctx, "mcp proposal: holding failed", "server", prov.Name, "vessel", v.Vessel, "error", err)
		http.Error(w, "the call could not be held, so nothing was proposed", http.StatusInternalServerError)
		return
	}
	slog.InfoContext(ctx, "mcp proposal held", "server", prov.Name, "vessel", v.Vessel, "tool", req.Tool,
		"changeSet", set.ID, "call", seq)
	if seq == 1 {
		p.notifyTarget(ctx, set.ID, hold)
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"id": set.ID, "call": seq, "calls": set.CallCount,
		"text": proposedText(set, target, seq, lapsed)})
}

// targetConnection is the server as target's own packs define it, and target's token for it; a
// non-zero status says why there is none.
func (p *MCPProposals) targetConnection(ctx context.Context, targetID, target, server string,
) (mcpgrant.Provider, string, int, string) {
	servers, err := p.Servers.ForUser(ctx, targetID)
	if err != nil {
		return mcpgrant.Provider{}, "", http.StatusBadGateway, "reading " + target + "'s packs failed"
	}
	s, ok := servers[server]
	if !ok || s.Auth != mcpspec.AuthOAuth {
		return mcpgrant.Provider{}, "", http.StatusNotFound, target + "'s sessions have no connectable server " + server
	}
	prov, err := p.Grants.Provider(ctx, s)
	if err != nil {
		return mcpgrant.Provider{}, "", http.StatusBadGateway, s.DisplayTitle() + " is not usable: " + err.Error()
	}
	token, err := p.tokenStore(prov).AccessToken(ctx, targetID)
	switch {
	case errors.Is(err, mcpgrant.ErrNotConnected):
		return prov, "", http.StatusConflict, target + " has not connected " + prov.Title + " in Poseidon Settings"
	case err != nil:
		return prov, "", http.StatusBadGateway, prov.Title + " credential unavailable"
	}
	return prov, token, 0, ""
}

func (p *MCPProposals) tokenStore(prov mcpgrant.Provider) grantTokens {
	if p.tokens != nil {
		return p.tokens(prov)
	}
	return p.Grants.Store(p.Grants.Client(prov))
}

// checkTool admits only a write of target's tool list: a proposal is never a way to read their account,
// and every write waits for them, even one their pack file sends unheld.
func (p *MCPProposals) checkTool(ctx context.Context, prov mcpgrant.Provider, targetID, target, token, tool string,
	args json.RawMessage) (string, int, string) {
	if !prov.AllowTool(tool) {
		msg := "tool " + tool + " is not available on " + target + "'s " + prov.Title + " connection"
		return "", http.StatusForbidden, msg
	}
	t, kind, err := p.classify(ctx, prov, targetID, token, tool)
	switch {
	case err != nil:
		return "", http.StatusBadGateway, prov.Title + " could not be asked which tools are read-only; try again"
	case kind == mcpgrant.KindUnknown:
		return "", http.StatusBadRequest, "tool " + tool + " is not in " + prov.Title + "'s tool list"
	case kind != mcpgrant.KindWrite:
		return "", http.StatusBadRequest, tool + " only reads; read with your own connection, never someone else's"
	}
	if p.Stage != nil {
		found, err := stagedImages(ctx, p.Stage, targetID, takesFile(prov.MCPURL, tool), args)
		if err != nil || len(found) > 0 {
			return "", http.StatusBadRequest, "a proposal cannot carry staged files; link the file another way"
		}
	}
	return t.Title, 0, ""
}

func (p *MCPProposals) classify(ctx context.Context, prov mcpgrant.Provider, targetID, token, tool string,
) (mcpgrant.Tool, mcpgrant.Kind, error) {
	key := prov.Name + "|" + targetID + "|" + prov.MCPURL
	return p.tools.Classify(ctx, key, tool, func(ctx context.Context) ([]mcpgrant.Tool, error) {
		client := p.HTTP
		if client == nil {
			client = http.DefaultClient
		}
		u := &mcpgrant.Upstream{URL: prov.MCPURL, Token: token, HTTP: client, Title: prov.Title}
		defer u.Close(ctx)
		if err := u.Initialize(ctx); err != nil {
			return nil, err
		}
		return u.ListTools(ctx)
	})
}

// notifyTarget DMs the person a new proposal waits on, with its page; it keeps the request's values
// but not its cancellation.
func (p *MCPProposals) notifyTarget(reqCtx context.Context, id int64, in mcpchanges.Hold) {
	if p.Notify == nil {
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(reqCtx), 20*time.Second)
		defer cancel()
		var b strings.Builder
		fmt.Fprintf(&b, "*%s:* %s's Poseidon session proposed a change to your account. Nothing changes unless you "+
			"approve it.\n", in.ServerTitle, mcpchanges.EmailsOf(ctx, p.People, in.ProposedBy)[in.ProposedBy])
		if p.DashboardURL != "" {
			fmt.Fprintf(&b, "Review: %s/inbox/mcp-changes/%d\n", p.DashboardURL, id)
		}
		fmt.Fprintf(&b, "Tool: `%s`\n", in.Tool)
		b.WriteString("Stop their proposals any time in Poseidon Settings → MCP servers.")
		if err := p.Notify(ctx, in.OwnerID, b.String()); err != nil {
			slog.WarnContext(ctx, "mcp proposal: notification failed", "changeSet", id, "error", err)
		}
	}()
}

func proposedText(set *mcpchanges.Set, target string, seq int, lapsed int64) string {
	var b strings.Builder
	if lapsed != 0 {
		fmt.Fprintf(&b, "Change set %d lapsed without a decision, so this call starts a new one. ", lapsed)
	}
	fmt.Fprintf(&b, "Proposed to %s as change set %d on %s (call %d of %d). Nothing has changed yet; only they can "+
		"approve it, on their own page.\n\n", target, set.ID, set.Title(), seq, set.CallCount)
	b.WriteString("Further proposals to them from this chat on this server join the same change set until they decide; " +
		"make every call the task needs first.\n")
	writeSetCommands(&b, set)
	b.WriteString("Then end your turn. You will be woken with the outcome: applied, failed or rejected with " +
		"their reason. The calls' results are their account data and never reach this chat.")
	return b.String()
}

func jsonObject(raw json.RawMessage) bool {
	var m map[string]json.RawMessage
	return json.Unmarshal(raw, &m) == nil && m != nil
}

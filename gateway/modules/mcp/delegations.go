package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/RapidataAI/poseidon-core/gateway/modules/mcp/mcpchanges"
	"github.com/RapidataAI/poseidon-core/pkg/mcpspec"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
)

type delegationStore interface {
	Delegations(ctx context.Context, target string) ([]mcpchanges.Delegation, error)
	Delegate(ctx context.Context, target, proposer, server string) error
	Undelegate(ctx context.Context, target, proposer, server string) ([]int64, error)
}

type proposalRejecter interface {
	Reject(ctx context.Context, id int64, caller, reason string) (*mcpchanges.Set, *moduleapi.HTTPError)
}

// MCPDelegations serves /api/mcp-delegations: the caller's list of teammates whose sessions may
// propose write calls to one of the caller's oauth servers. GET lists, POST {proposer, serverId}
// adds, DELETE ?proposer=&serverId= removes and rejects that teammate's pending proposals there.
// A teammate is named by their email on the wire and stored by their users.id.
type MCPDelegations struct {
	Store   delegationStore
	Servers moduleapi.PackMCPIndex
	Decider proposalRejecter
	People  moduleapi.Users
}

type delegationJSON struct {
	Proposer  string `json:"proposer"`
	ServerID  string `json:"serverId"`
	CreatedAt string `json:"createdAt,omitempty"`
}

func (h *MCPDelegations) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	viewer, _ := moduleapi.ViewerFromContext(ctx)
	me := viewer.UserID
	if me == "" {
		moduleapi.WriteError(w, http.StatusUnauthorized, "unauthenticated", "sign in first")
		return
	}
	switch r.Method {
	case http.MethodGet:
		ds, err := h.Store.Delegations(ctx, me)
		if err != nil {
			moduleapi.WriteError(w, http.StatusInternalServerError, "internal", "failed to list delegations")
			return
		}
		ids := make([]string, len(ds))
		for i, d := range ds {
			ids[i] = d.Proposer
		}
		emails := mcpchanges.EmailsOf(ctx, h.People, ids...)
		out := make([]delegationJSON, 0, len(ds))
		for _, d := range ds {
			out = append(out, delegationJSON{Proposer: emails[d.Proposer], ServerID: d.ServerID,
				CreatedAt: d.CreatedAt.UTC().Format(time.RFC3339)})
		}
		moduleapi.WriteJSON(w, out)
	case http.MethodPost:
		var req delegationJSON
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<10)).Decode(&req); err != nil {
			moduleapi.WriteError(w, http.StatusBadRequest, "bad_request", `want {"proposer": "<email>", "serverId": "<id>"}`)
			return
		}
		proposer, ok := h.teammate(w, r, req.Proposer)
		if !ok {
			return
		}
		if proposer.ID == me {
			moduleapi.WriteError(w, http.StatusBadRequest, "bad_proposer", "name a teammate's email, not your own")
			return
		}
		servers, err := h.Servers.ForUser(ctx, me)
		if err != nil {
			moduleapi.WriteError(w, http.StatusBadGateway, "internal", "failed to read your packs")
			return
		}
		if s, ok := servers[req.ServerID]; !ok || s.Auth != mcpspec.AuthOAuth {
			moduleapi.WriteError(w, http.StatusBadRequest, "bad_server", "name one of your sign-in (OAuth) MCP servers")
			return
		}
		if err := h.Store.Delegate(ctx, me, proposer.ID, req.ServerID); err != nil {
			moduleapi.WriteError(w, http.StatusInternalServerError, "internal", "failed to save the delegation")
			return
		}
		moduleapi.WriteJSON(w, delegationJSON{Proposer: proposer.Email, ServerID: req.ServerID})
	case http.MethodDelete:
		proposer, ok := h.teammate(w, r, r.URL.Query().Get("proposer"))
		if !ok {
			return
		}
		server := strings.TrimSpace(r.URL.Query().Get("serverId"))
		pending, err := h.Store.Undelegate(ctx, me, proposer.ID, server)
		if errors.Is(err, mcpchanges.ErrNotFound) {
			moduleapi.WriteError(w, http.StatusNotFound, "not_found", "no such delegation")
			return
		}
		if err != nil {
			moduleapi.WriteError(w, http.StatusInternalServerError, "internal", "failed to remove the delegation")
			return
		}
		// The delegation is already gone, so a cancelled request must not leave its proposals pending.
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
		defer cancel()
		reason := viewer.Email + " stopped letting you propose changes to " + server
		for _, id := range pending {
			if _, derr := h.Decider.Reject(ctx, id, me, reason); derr != nil {
				slog.WarnContext(ctx, "mcp delegations: rejecting a pending proposal failed", "id", id, "error", derr.Message)
			}
		}
		w.WriteHeader(http.StatusNoContent)
	default:
		moduleapi.WriteError(w, http.StatusMethodNotAllowed, "method", "want GET, POST or DELETE")
	}
}

// teammate is the person whose contact email is email, writing the error itself when there is none.
func (h *MCPDelegations) teammate(w http.ResponseWriter, r *http.Request, email string) (moduleapi.User, bool) {
	norm := moduleapi.NormalizeEmail(email)
	if norm == "" {
		moduleapi.WriteError(w, http.StatusBadRequest, "bad_proposer", "name a teammate's email")
		return moduleapi.User{}, false
	}
	u, ok, err := h.People.Lookup(r.Context(), norm)
	switch {
	case err != nil:
		moduleapi.WriteError(w, http.StatusBadGateway, "internal", "failed to look up "+norm)
		return moduleapi.User{}, false
	case !ok:
		moduleapi.WriteError(w, http.StatusNotFound, "unknown_proposer", norm+" has never signed in to Poseidon")
		return moduleapi.User{}, false
	}
	return u, true
}

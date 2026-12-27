package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/RapidataAI/poseidon-core/gateway/modules/mcp/mcpchanges"
	"github.com/RapidataAI/poseidon-core/pkg/dumpapi"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
)

// overlayKey is the session field listing a vessel's held change sets.
const overlayKey = "pendingMcpChanges"

// changeSets serves /api/mcp-changes and the pendingMcpChanges overlay from the decider.
type changeSets struct {
	d   *mcpchanges.Decider
	pub dumpapi.Publisher
}

// mcpChangeResponse is one change set. Calls (and their arguments) are present only for the
// account owner: they are the owner's mail, documents and calendar, not the chat's.
type mcpChangeResponse struct {
	ID           int64           `json:"id"`
	VesselName   string          `json:"vesselName"`
	SessionKey   string          `json:"sessionKey,omitempty"`
	OwnerID      string          `json:"ownerId"`
	OwnerEmail   string          `json:"ownerEmail"`
	ProposedBy   string          `json:"proposedBy,omitempty"`
	ServerID     string          `json:"serverId"`
	ServerTitle  string          `json:"serverTitle"`
	State        string          `json:"state"`
	Summary      string          `json:"summary,omitempty"`
	SHA256       string          `json:"sha256,omitempty"`
	CallCount    int             `json:"callCount"`
	DecidedBy    string          `json:"decidedBy,omitempty"`
	RejectReason string          `json:"rejectReason,omitempty"`
	CreatedAt    string          `json:"createdAt"`
	ExpiresAt    string          `json:"expiresAt"`
	Calls        []mcpChangeCall `json:"calls,omitempty"`
	Publishes    *mcpPublishes   `json:"publishes,omitempty"`
}

type mcpChangeCall struct {
	Seq       int    `json:"seq"`
	Tool      string `json:"tool"`
	ToolTitle string `json:"toolTitle,omitempty"`
	// Arguments are the bytes the agent sent, verbatim; the approval is bound to them.
	Arguments string `json:"arguments"`
	Result    string `json:"result,omitempty"`
	Executed  bool   `json:"executed"`
	IsError   bool   `json:"isError,omitempty"`
}

func (c changeSets) response(ctx context.Context, s *mcpchanges.Set, withCalls bool) mcpChangeResponse {
	out := toMCPChangeResponse(s, peopleOf(ctx, c.d.People, s), withCalls)
	if withCalls {
		out.Publishes = publishesOf(ctx, c.pub, s)
	}
	return out
}

// peopleOf names everyone the sets mention by email, in one read.
func peopleOf(ctx context.Context, people moduleapi.Users, sets ...*mcpchanges.Set) map[string]string {
	ids := make([]string, 0, 3*len(sets))
	for _, s := range sets {
		ids = append(ids, s.OwnerID, s.ProposedBy, s.DecidedBy)
	}
	return mcpchanges.EmailsOf(ctx, people, ids...)
}

func toMCPChangeResponse(s *mcpchanges.Set, emails map[string]string, withCalls bool) mcpChangeResponse {
	out := mcpChangeResponse{ID: s.ID, VesselName: s.VesselName, SessionKey: s.SessionKey,
		OwnerID: s.OwnerID, OwnerEmail: emails[s.OwnerID],
		ProposedBy: emails[s.ProposedBy], ServerID: s.ServerID, ServerTitle: s.Title(),
		State: s.State, Summary: s.Summary,
		CallCount: s.CallCount, DecidedBy: emails[s.DecidedBy], RejectReason: s.RejectReason,
		CreatedAt: s.CreatedAt.UTC().Format(time.RFC3339), ExpiresAt: s.ExpiresAt.UTC().Format(time.RFC3339)}
	if !withCalls {
		return out
	}
	out.SHA256 = s.SHA256
	for _, c := range s.Calls {
		call := mcpChangeCall{Seq: c.Seq, Tool: c.Tool, ToolTitle: c.ToolTitle, Arguments: c.Arguments, IsError: c.IsError}
		if c.Result != nil {
			call.Executed, call.Result = true, mcpchanges.ResultText(*c.Result)
		}
		out.Calls = append(out.Calls, call)
	}
	return out
}

// handle serves GET /api/mcp-changes/{id} (calls for the account owner only) and
// POST …/approve {"sha256"} or …/reject {"reason"}, both the owner's alone.
func (c changeSets) handle(w http.ResponseWriter, r *http.Request) {
	d := c.d
	rest := strings.Trim(strings.TrimPrefix(r.URL.Path, "/api/mcp-changes"), "/")
	idPart, action, _ := strings.Cut(rest, "/")
	id, err := strconv.ParseInt(idPart, 10, 64)
	if err != nil || id <= 0 {
		moduleapi.WriteError(w, http.StatusBadRequest, "bad_id", "change set id must be a positive integer")
		return
	}
	viewer, _ := moduleapi.ViewerFromContext(r.Context())
	caller := viewer.UserID
	switch {
	case r.Method == http.MethodGet && action == "":
		set, err := d.Store.Get(r.Context(), id)
		if errors.Is(err, mcpchanges.ErrNotFound) {
			moduleapi.WriteError(w, http.StatusNotFound, "not_found", "change set not found")
			return
		}
		if err != nil {
			moduleapi.WriteError(w, http.StatusInternalServerError, "internal", "failed to read the change set")
			return
		}
		moduleapi.WriteJSON(w, c.response(r.Context(), set, caller != "" && caller == set.OwnerID))
	case r.Method == http.MethodPost && action == "approve":
		var req struct {
			SHA256 string `json:"sha256"`
		}
		_ = json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<10)).Decode(&req)
		set, derr := d.Approve(r.Context(), id, caller, req.SHA256)
		if derr != nil {
			moduleapi.WriteHTTPError(w, derr)
			return
		}
		moduleapi.WriteJSON(w, c.response(r.Context(), set, true))
	case r.Method == http.MethodPost && action == "reject":
		var req struct {
			Reason string `json:"reason"`
		}
		_ = json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10)).Decode(&req)
		set, derr := d.Reject(r.Context(), id, caller, req.Reason)
		if derr != nil {
			moduleapi.WriteHTTPError(w, derr)
			return
		}
		moduleapi.WriteJSON(w, c.response(r.Context(), set, true))
	default:
		moduleapi.WriteError(w, http.StatusNotFound, "not_found", "want GET /api/mcp-changes/{id} or POST …/approve|reject")
	}
}

// pendingFor reads each vessel's held change sets, without their calls. Best-effort.
func (c changeSets) pendingFor(ctx context.Context, names []string) map[string][]mcpChangeResponse {
	if len(names) == 0 {
		return nil
	}
	pending, err := c.d.Store.PendingForVessels(ctx, names)
	if err != nil {
		slog.WarnContext(ctx, "sessions: read held MCP changes failed", "err", err)
		return nil
	}
	var all []*mcpchanges.Set
	for _, sets := range pending {
		all = append(all, sets...)
	}
	emails := peopleOf(ctx, c.d.People, all...)
	out := make(map[string][]mcpChangeResponse, len(pending))
	for name, sets := range pending {
		for _, set := range sets {
			out[name] = append(out[name], toMCPChangeResponse(set, emails, false))
		}
	}
	return out
}

// askOfHeldSets asks the chat's own person only about their own sets: a proposal waits on its
// target, whose Inbox already has it.
func askOfHeldSets(_ string, v json.RawMessage) string {
	var sets []struct {
		ProposedBy string `json:"proposedBy"`
	}
	if json.Unmarshal(v, &sets) != nil {
		return ""
	}
	for _, s := range sets {
		if s.ProposedBy == "" {
			return "A write waits for your approval"
		}
	}
	return ""
}

// overlay is a Pending overlay: a session card shows its held sets while it waits on the owner,
// derived on every read so the card keeps flagging while the pod sleeps.
func (c changeSets) overlay() moduleapi.SessionOverlay {
	return moduleapi.SessionOverlay{
		Keys:    []string{overlayKey},
		Pending: true,
		Asks:    askOfHeldSets,
		ReadSummary: moduleapi.NeedsYouWhere(func(ctx context.Context, names []string) (map[string]bool, error) {
			pending, err := c.d.Store.PendingForVessels(ctx, names)
			out := make(map[string]bool, len(pending))
			for name, sets := range pending {
				out[name] = slices.ContainsFunc(sets, func(s *mcpchanges.Set) bool { return s.ProposedBy == "" })
			}
			return out, err
		}),
		Read: func(ctx context.Context, _ moduleapi.Viewer, rows []moduleapi.OverlayRow) ([]map[string]any, error) {
			names := make([]string, 0, len(rows))
			for _, r := range rows {
				if r.Vessel != "" {
					names = append(names, r.Vessel)
				}
			}
			found := c.pendingFor(ctx, names)
			out := make([]map[string]any, len(rows))
			for i, r := range rows {
				out[i] = map[string]any{}
				if x := found[r.Vessel]; len(x) > 0 && r.Vessel != "" {
					out[i][overlayKey] = x
				}
			}
			return out, nil
		},
	}
}

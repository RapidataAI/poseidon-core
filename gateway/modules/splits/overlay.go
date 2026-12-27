package splits

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
)

// The session keys the module writes: a pending split (its size on a summary), and the latest
// decision on one.
const (
	keyProposal     = "proposal"
	keyProposalSize = "proposalSize"
	keySplit        = "split"
)

// proposalJSON is a pending split as the approval card reads it.
type proposalJSON struct {
	Subtasks    []subtaskJSON `json:"subtasks"`
	RequestedAt *string       `json:"requestedAt,omitempty"`
	// AutoBudget is the feature's auto-approved children so far against its limit, on a
	// single session's card only.
	AutoBudget *budgetJSON `json:"autoBudget,omitempty"`
}

type budgetJSON struct {
	Used  int `json:"used"`
	Limit int `json:"limit"`
}

type subtaskJSON struct {
	Repo       string `json:"repo,omitempty"`
	Goal       string `json:"goal"`
	SeedPrompt string `json:"seedPrompt,omitempty"`
	// Model and Effort are this child's pins; empty inherits the node's, which the card shows.
	Model  string `json:"model,omitempty"`
	Effort string `json:"effort,omitempty"`
	// Machine is the child's machine profile; empty is standard.
	Machine string `json:"machine,omitempty"`
	// Detached spawns as its own feature root, so the card says so before a human books it.
	Detached bool `json:"detached,omitempty"`
}

type splitJSON struct {
	Status    string      `json:"status"`
	Auto      bool        `json:"auto,omitempty"`
	DecidedBy *personJSON `json:"decidedBy,omitempty"`
	DecidedAt string      `json:"decidedAt,omitempty"`
}

type personJSON struct {
	Email string `json:"email"`
	Name  string `json:"name"`
}

// proposalOverlay serves a vessel's pending split, which asks its owner for a decision, on
// every render that carries the work record.
func proposalOverlay(st *Store) moduleapi.SessionOverlay {
	return moduleapi.SessionOverlay{
		Keys: []string{keyProposal, keyProposalSize}, Pending: true, Asks: asksApproval, ReadSummary: proposalSummary(st),
		Read: func(ctx context.Context, _ moduleapi.Viewer, rows []moduleapi.OverlayRow) ([]map[string]any, error) {
			pending, err := st.Pending(ctx, vesselsOf(rows))
			if err != nil {
				return nil, err
			}
			out := make([]map[string]any, len(rows))
			for i, r := range rows {
				p := pending[r.Vessel]
				if p == nil || r.Vessel == "" || !r.Work {
					continue
				}
				js := proposalJSON{Subtasks: make([]subtaskJSON, 0, len(p.Subtasks))}
				if !p.RequestedAt.IsZero() {
					at := p.RequestedAt.Format(time.RFC3339)
					js.RequestedAt = &at
				}
				for _, s := range p.Subtasks {
					js.Subtasks = append(js.Subtasks, subtaskJSON(s))
				}
				if r.Card {
					js.AutoBudget = budgetOf(ctx, st, r.Vessel)
				}
				out[i] = map[string]any{keyProposal: js}
			}
			return out, nil
		},
	}
}

// proposalSize is a pending split on a summary: how many children, and how many of them detached.
type proposalSize struct {
	Subtasks int `json:"subtasks"`
	Detached int `json:"detached"`
}

func proposalSummary(st *Store,
) func(context.Context, moduleapi.Viewer, []moduleapi.OverlayRow) ([]moduleapi.SessionSummaryPatch, error) {
	return func(ctx context.Context, _ moduleapi.Viewer, rows []moduleapi.OverlayRow,
	) ([]moduleapi.SessionSummaryPatch, error) {
		pending, err := st.Pending(ctx, vesselsOf(rows))
		if err != nil {
			return nil, err
		}
		out := make([]moduleapi.SessionSummaryPatch, len(rows))
		for i, r := range rows {
			p := pending[r.Vessel]
			if p == nil || r.Vessel == "" || !r.Work {
				continue
			}
			size := proposalSize{Subtasks: len(p.Subtasks)}
			for _, s := range p.Subtasks {
				if s.Detached {
					size.Detached++
				}
			}
			b, err := json.Marshal(size)
			if err != nil {
				return nil, err
			}
			out[i] = moduleapi.SessionSummaryPatch{NeedsYou: true, Fields: map[string]json.RawMessage{keyProposalSize: b}}
		}
		return out, nil
	}
}

// budgetOf is how much of the vessel's feature's auto-approval budget is spent, so the
// approver can size a grant; nil when it cannot be read.
func budgetOf(ctx context.Context, st *Store, vessel string) *budgetJSON {
	root, _, err := st.Root(ctx, vessel)
	if err != nil {
		return nil
	}
	b, err := st.Budget(ctx, root)
	if err != nil {
		return nil
	}
	return &budgetJSON{Used: b.Spawned, Limit: AutoApproveMaxNodes + b.Granted}
}

// asksApproval words a pending split as the ask a chat's state shows.
func asksApproval(_ string, value json.RawMessage) string {
	var p proposalJSON
	if json.Unmarshal(value, &p) != nil || len(p.Subtasks) == 0 {
		return ""
	}
	noun := "vessels"
	if len(p.Subtasks) == 1 {
		noun = "vessel"
	}
	return fmt.Sprintf("Approve splitting this into %d child %s", len(p.Subtasks), noun)
}

// splitOverlay serves who approved or rejected a tracked vessel's latest split, and when, on
// every render that carries the work record.
func splitOverlay(st *Store) moduleapi.SessionOverlay {
	return moduleapi.SessionOverlay{
		Keys: []string{keySplit},
		Read: func(ctx context.Context, _ moduleapi.Viewer, rows []moduleapi.OverlayRow) ([]map[string]any, error) {
			names := vesselsOf(rows)
			decided, err := st.Decisions(ctx, names)
			if err != nil || len(decided) == 0 {
				return make([]map[string]any, len(rows)), err
			}
			out := make([]map[string]any, len(rows))
			for i, r := range rows {
				d, ok := decided[r.Vessel]
				if !ok || !r.Work {
					continue
				}
				js := splitJSON{Status: d.Status, Auto: d.Auto}
				if d.By.Email != "" {
					js.DecidedBy = &personJSON{Email: d.By.Email, Name: d.By.Name}
				}
				if !d.At.IsZero() {
					js.DecidedAt = d.At.UTC().Format(time.RFC3339)
				}
				out[i] = map[string]any{keySplit: js}
			}
			return out, nil
		},
	}
}

func vesselsOf(rows []moduleapi.OverlayRow) []string {
	names := make([]string, 0, len(rows))
	for _, r := range rows {
		if r.Vessel != "" {
			names = append(names, r.Vessel)
		}
	}
	return names
}

// approvals is the Inbox section of the owner's vessels waiting on a split decision.
type approvals struct{ store *Store }

func (approvals) Bucket() moduleapi.InboxBucket {
	return moduleapi.InboxBucket{Key: "approvals", Kind: "approval", Order: 10}
}

func (a approvals) Items(ctx context.Context, req moduleapi.InboxRequest) ([]moduleapi.InboxItem, error) {
	var names []string
	titles := map[string]string{}
	for _, v := range req.Vessels {
		if req.Owner != "" && v.OwnerID == req.Owner {
			names = append(names, v.Name)
			titles[v.Name] = v.Title
		}
	}
	pending, err := a.store.Pending(ctx, names)
	if err != nil {
		return nil, err
	}
	var items []moduleapi.InboxItem
	for _, name := range names {
		if p := pending[name]; p != nil {
			items = append(items, moduleapi.InboxItem{Kind: "approval", Title: titles[name], Vessel: name,
				Reason: "decomposition awaiting approval", UpdatedAt: moduleapi.InboxTime(p.RequestedAt)})
		}
	}
	moduleapi.SortInboxItems(items)
	return items, nil
}

package mcpchanges

import (
	"context"
	"fmt"

	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
)

// InboxBucket is the held MCP change sets waiting on the account's owner.
var InboxBucket = moduleapi.InboxBucket{Key: "mcpChanges", Kind: "mcp_change", Order: 30}

// InboxSource lists the change sets only the owner can decide: the account is theirs.
type InboxSource struct {
	Store  *Store
	People moduleapi.Users
}

// Bucket implements moduleapi.InboxSource.
func (InboxSource) Bucket() moduleapi.InboxBucket { return InboxBucket }

// Items implements moduleapi.InboxSource; no sets is [] rather than null.
func (s InboxSource) Items(ctx context.Context, req moduleapi.InboxRequest) ([]moduleapi.InboxItem, error) {
	sets, err := s.Store.PendingForOwner(ctx, req.Owner)
	if err != nil {
		return nil, err
	}
	titles := make(map[string]string, len(req.Vessels))
	for _, v := range req.Vessels {
		titles[v.Name] = v.Title
	}
	proposers := make([]string, 0, len(sets))
	for _, set := range sets {
		proposers = append(proposers, set.ProposedBy)
	}
	emails := EmailsOf(ctx, s.People, proposers...)
	out := make([]moduleapi.InboxItem, 0, len(sets))
	for _, set := range sets {
		reason := set.Summary
		if reason == "" {
			reason = fmt.Sprintf("%d held change(s)", set.CallCount)
		}
		if set.ProposedBy != "" {
			// No vessel: the item opens the set's own page, since the proposer's chat is not the owner's to open.
			out = append(out, moduleapi.InboxItem{Kind: InboxBucket.Kind,
				Title:    "Proposed by " + emails[set.ProposedBy],
				ChangeID: set.ID, Reason: set.Title() + ": " + reason,
				UpdatedAt: moduleapi.InboxTime(set.CreatedAt)})
			continue
		}
		title := titles[set.VesselName]
		if title == "" {
			title = set.Title() + " change set"
		}
		out = append(out, moduleapi.InboxItem{Kind: InboxBucket.Kind, Title: title, Vessel: set.VesselName,
			SessionKey: set.SessionKey, ChangeID: set.ID, Reason: set.Title() + ": " + reason,
			UpdatedAt: moduleapi.InboxTime(set.CreatedAt)})
	}
	moduleapi.SortInboxItems(out)
	return out, nil
}

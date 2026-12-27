package web

import (
	"context"
	"fmt"
	"strings"

	"github.com/RapidataAI/poseidon-core/gateway/internal/packs"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
)

// packDecider is *agentapi.PackDecisions.
type packDecider interface {
	Decide(ctx context.Context, pack string, rev int64, by moduleapi.Person, approve bool, reason string) (packs.Revision, error)
}

// PackProposalInbox fills the Inbox section of pack changes agents proposed for the person.
func PackProposalInbox(members *packs.Store) moduleapi.InboxSource {
	return packProposalSource{members}
}

type packProposalSource struct{ members *packs.Store }

func (packProposalSource) Bucket() moduleapi.InboxBucket { return moduleapi.PackProposalInboxBucket() }

func (s packProposalSource) Items(ctx context.Context, req moduleapi.InboxRequest) ([]moduleapi.InboxItem, error) {
	props, err := s.members.PendingProposals(ctx, req.Owner)
	if err != nil {
		return nil, err
	}
	items := make([]moduleapi.InboxItem, 0, len(props))
	for _, p := range props {
		title := p.Pack
		if m := strings.TrimSpace(p.Message); m != "" {
			title += ": " + m
		}
		items = append(items, moduleapi.InboxItem{
			Kind:       moduleapi.PackProposalInboxBucket().Kind,
			Title:      title,
			Vessel:     p.Vessel,
			SessionKey: p.SessionKey,
			Pack:       p.Pack,
			Rev:        p.Rev,
			Reason:     proposalReason(p, req.Owner),
			UpdatedAt:  moduleapi.InboxTime(p.CreatedAt),
		})
	}
	return items, nil
}

func proposalReason(p packs.Revision, owner string) string {
	if p.AuthorID == owner {
		return fmt.Sprintf("Proposal %d waits for your approval", p.Rev)
	}
	return fmt.Sprintf("Proposal %d from %s waits for your approval", p.Rev, p.AuthorEmail)
}

package runs

import (
	"context"

	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
)

// InboxBucket is the write runs waiting on their author's decision.
var InboxBucket = moduleapi.InboxBucket{Key: "writeRuns", Kind: "write_run", Order: 20}

// InboxSource lists the undecided write runs the owner proposed (only its author approves one and
// only its author or an admin rejects it), titled after its session, else the run's slug.
type InboxSource struct{ Store *Store }

// Bucket implements moduleapi.InboxSource.
func (InboxSource) Bucket() moduleapi.InboxBucket { return InboxBucket }

// Items implements moduleapi.InboxSource.
func (s InboxSource) Items(ctx context.Context, req moduleapi.InboxRequest) ([]moduleapi.InboxItem, error) {
	if len(req.Vessels) == 0 {
		return nil, nil
	}
	names := make([]string, 0, len(req.Vessels))
	for _, v := range req.Vessels {
		names = append(names, v.Name)
	}
	// A chat's author need not own the pod, so every listed vessel is read.
	byVessel, err := s.Store.PendingForVessels(ctx, names)
	if err != nil {
		return nil, err
	}
	return inboxItems(req, byVessel), nil
}

func inboxItems(req moduleapi.InboxRequest, byVessel map[string][]*Run) []moduleapi.InboxItem {
	var out []moduleapi.InboxItem
	// Vessel-scan order, not map order, so same-second ties stay put between polls.
	for _, v := range req.Vessels {
		for _, r := range byVessel[v.Name] {
			if req.Owner == "" || r.AuthorID != req.Owner {
				continue
			}
			title := v.Title
			if title == "" {
				title = r.Slug
			}
			out = append(out, moduleapi.InboxItem{
				Kind:       InboxBucket.Kind,
				Title:      title,
				Vessel:     r.VesselName,
				RunID:      r.ID,
				SessionKey: r.SessionKey,
				Reason:     r.Intent,
				UpdatedAt:  moduleapi.InboxTime(r.CreatedAt),
			})
		}
	}
	moduleapi.SortInboxItems(out)
	return out
}

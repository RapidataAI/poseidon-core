package packs

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"maps"

	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"

	"github.com/jackc/pgx/v5"

	"github.com/RapidataAI/poseidon-core/gateway/internal/db"
	"github.com/RapidataAI/poseidon-core/gateway/internal/db/sqlc"
	"github.com/RapidataAI/poseidon-core/pkg/packs"
)

var (
	// ErrNotProposed is a decision on a revision that is not a proposal still waiting.
	ErrNotProposed = errors.New("that revision is not a proposal waiting for a decision")
	// ErrOutdated is an approval whose files changed since the proposal; it is marked outdated.
	ErrOutdated = errors.New("the pack changed the same files since this was proposed; the agent has to propose again")
)

// Decide settles proposal rev of pack as decider. An approval publishes the proposal's changes on the newest
// live revision, unless one of its files changed there since it was proposed: then it is outdated (ErrOutdated).
// It returns the proposal as decided and, for an approval, the live revision published.
func (s *Store) Decide(ctx context.Context, pack string, rev int64, decider Author, approve bool,
	image ImageTree) (proposal, applied Revision, err error) {
	outdated := false
	err = s.inTx(ctx, func(q *sqlc.Queries) error {
		row, err := q.GetRevision(ctx, sqlc.GetRevisionParams{Pack: pack, Rev: rev})
		if errors.Is(err, pgx.ErrNoRows) || (err == nil && row.State != StateProposed) {
			return ErrNotProposed
		}
		if err != nil {
			return err
		}
		proposal = revisionFromRow(row)
		state, appliedRev := StateRejected, int64(0)
		if approve {
			if applied, err = applyProposal(ctx, q, proposal, decider, image); errors.Is(err, ErrOutdated) {
				state, outdated = StateOutdated, true
			} else if err != nil {
				return err
			} else {
				state, appliedRev = StateApproved, applied.Rev
			}
		}
		deciderID, err := authorUUID(decider)
		if err != nil {
			return err
		}
		decidedBy, err := q.DecideProposal(ctx, sqlc.DecideProposalParams{Pack: pack, Rev: rev, State: state,
			DeciderID: deciderID, AppliedRev: nonZero(appliedRev)})
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNotProposed
		}
		if err != nil {
			return err
		}
		proposal.State, proposal.AppliedRev = state, appliedRev
		if decidedBy != nil {
			proposal.DecidedBy = *decidedBy
		}
		return nil
	})
	if err == nil && outdated {
		err = ErrOutdated
	}
	return proposal, applied, err
}

// Withdraw marks a pending proposal rev of pack withdrawn when vessel (and sessionKey, if both are set)
// matches the one that proposed it.
func (s *Store) Withdraw(ctx context.Context, pack string, rev int64, vessel, sessionKey string) (Revision, error) {
	var proposal Revision
	err := s.inTx(ctx, func(q *sqlc.Queries) error {
		row, err := q.GetRevision(ctx, sqlc.GetRevisionParams{Pack: pack, Rev: rev})
		if errors.Is(err, pgx.ErrNoRows) || (err == nil && row.State != StateProposed) {
			return ErrNotProposed
		}
		if err != nil {
			return err
		}
		proposal = revisionFromRow(row)
		if vessel == "" || proposal.Vessel != vessel || (sessionKey != "" && proposal.SessionKey != "" && proposal.SessionKey != sessionKey) {
			return ErrNotProposed
		}
		_, err = q.DecideProposal(ctx, sqlc.DecideProposalParams{Pack: pack, Rev: rev, State: StateWithdrawn})
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNotProposed
		}
		if err != nil {
			return err
		}
		proposal.State = StateWithdrawn
		return nil
	})
	return proposal, err
}

// supersedeProposals withdraws earlier pending proposals from the same session on pack whose changed files overlap.
func supersedeProposals(ctx context.Context, q *sqlc.Queries, pack string, rev int64, vessel, sessionKey string,
	changed map[string]bool, image ImageTree) ([]int64, error) {
	if len(changed) == 0 {
		return nil, nil
	}
	rows, err := q.ProposedRevisionsBySession(ctx, sqlc.ProposedRevisionsBySessionParams{
		Pack: pack, Vessel: &vessel, SessionKey: &sessionKey, Rev: rev,
	})
	if err != nil {
		return nil, err
	}
	var withdrawn []int64
	for _, row := range rows {
		p := revisionFromRow(row)
		pChanged, err := proposalChangedPaths(ctx, q, p, image)
		if err != nil {
			return nil, err
		}
		if !pathsOverlap(pChanged, changed) {
			continue
		}
		_, err = q.DecideProposal(ctx, sqlc.DecideProposalParams{Pack: pack, Rev: p.Rev, State: StateWithdrawn})
		switch {
		case errors.Is(err, pgx.ErrNoRows):
		case err != nil:
			return nil, err
		default:
			withdrawn = append(withdrawn, p.Rev)
		}
	}
	return withdrawn, nil
}

func proposalChangedPaths(ctx context.Context, q *sqlc.Queries, p Revision, image ImageTree) (map[string]bool, error) {
	proposed, err := revisionTree(ctx, q, p.Pack, p.Rev)
	if err != nil {
		return nil, err
	}
	parent := packs.Tree{}
	if p.ParentRev > 0 {
		if parent, err = revisionTree(ctx, q, p.Pack, p.ParentRev); err != nil {
			return nil, err
		}
	} else if image != nil {
		if t, ok := image(p.Pack); ok {
			parent = t
		}
	}
	return changedPaths(parent, proposed), nil
}

func pathsOverlap(a, b map[string]bool) bool {
	for p := range a {
		if b[p] {
			return true
		}
	}
	return false
}

// applyProposal publishes what p changed against its parent onto pack's newest live revision.
func applyProposal(ctx context.Context, q *sqlc.Queries, p Revision, decider Author, image ImageTree) (Revision, error) {
	proposed, err := revisionTree(ctx, q, p.Pack, p.Rev)
	if err != nil {
		return Revision{}, err
	}
	parent := packs.Tree{}
	if p.ParentRev > 0 {
		if parent, err = revisionTree(ctx, q, p.Pack, p.ParentRev); err != nil {
			return Revision{}, err
		}
	} else if image != nil {
		if t, ok := image(p.Pack); ok {
			parent = t
		}
	}
	latest, live, err := liveTree(ctx, q, p.Pack, image)
	if err != nil {
		return Revision{}, err
	}
	next := maps.Clone(live)
	for path := range changedPaths(parent, proposed) {
		if !sameFile(parent, live, path) && !sameFile(proposed, live, path) {
			return Revision{}, ErrOutdated
		}
		if after, ok := proposed[path]; ok {
			next[path] = after
		} else {
			delete(next, path)
		}
	}
	msg := fmt.Sprintf("%s (proposal %d by %s)", p.Message, p.Rev, p.AuthorEmail)
	return insertRevision(ctx, q, p.Pack, latest, next, Author{ID: decider.ID, Kind: KindHuman}, msg, image,
		StateLive, "")
}

func changedPaths(a, b packs.Tree) map[string]bool {
	out := map[string]bool{}
	for p := range a {
		if !sameFile(a, b, p) {
			out[p] = true
		}
	}
	for p := range b {
		if !sameFile(a, b, p) {
			out[p] = true
		}
	}
	return out
}

func sameFile(a, b packs.Tree, path string) bool {
	x, inA := a[path]
	y, inB := b[path]
	return inA == inB && bytes.Equal(x, y)
}

// PendingProposals lists the proposals waiting for userID's decision, newest first: the ones agents made acting
// for them on a pack they may publish, and for whoever manages the org pack each org pack proposal from someone
// who may not publish it.
func (s *Store) PendingProposals(ctx context.Context, userID string) ([]Revision, error) {
	id, err := db.ParseUUID(userID)
	if err != nil {
		return nil, nil
	}
	manager := s.can(ctx, userID, moduleapi.PermManageOrgPack)
	rows, err := s.q.PendingProposals(ctx, sqlc.PendingProposalsParams{UserID: id, Manager: manager})
	if err != nil {
		return nil, err
	}
	out := make([]Revision, 0, len(rows))
	for _, r := range rows {
		rev := revisionFromRow(r)
		if rev.AuthorID != userID && s.CanPublish(ctx, rev.AuthorID, rev.Pack) {
			continue
		}
		out = append(out, rev)
	}
	return out, nil
}

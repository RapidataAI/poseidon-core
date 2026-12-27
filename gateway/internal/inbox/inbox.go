// Package inbox builds everything waiting on one person for GET /api/inbox: core's
// five buckets, which mirror the board card's "Needs you", and the sources registered in the Registry.
package inbox

import (
	"cmp"
	"context"
	"fmt"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"time"

	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"
	"github.com/RapidataAI/poseidon-core/gateway/internal/attention"
	"github.com/RapidataAI/poseidon-core/gateway/internal/productitems"
	"github.com/RapidataAI/poseidon-core/gateway/internal/vessel"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
)

// Core's bucket kinds — the value of Item.Kind and the keys of Response.Counts.
const (
	KindQuestion = "question"
	KindBlocked  = "blocked"
	KindDraftPR  = "draft_pr"
)

// Item is one Inbox entry, a union across kinds: a work item carries Vessel to deep-link its
// chat, a PR one Repo/Number/URL for GitHub.
type Item = moduleapi.InboxItem

// Response is the wire shape served by both inbox endpoints.
type Response struct {
	Owner   string         `json:"owner"`
	Buckets Buckets        `json:"buckets"`
	Counts  map[string]int `json:"counts"`
}

// --- Distilled inputs to the pure bucketer (kept tiny so the bucketing logic is
// unit-tested over fixtures, independent of k8s/Postgres). ---

type prFact struct {
	Repo       string
	Number     int
	State      string // open | closed | merged
	Draft      bool   // open draft awaiting the owner's ready-for-review sign-off
	URL        string
	SessionKey string // the chat in the vessel that opened it; "" is its own
}

// vesselFact is the distilled per-vessel input. PRs come from the Postgres work record,
// Phase/Summary from the CR.
type vesselFact struct {
	Name    string
	Created time.Time
	OwnerID string
	Summary string
	Phase   string
	PRs     []prFact
	// Waiting is set when the agent on this vessel is blocked on the owner's
	// answer — an outstanding dashboard question or a mid-turn AskUserQuestion /
	// plan-review prompt. WaitReason is the question text; WaitAt is when it was
	// asked (nil for the activity-only case). Dismissed questions don't count; see attention.Waiting.
	Waiting    bool
	WaitReason string
	WaitAt     *time.Time
	// BlockDismissed is the block signature the owner last dismissed (empty if
	// none). When it matches the vessel's current block signature, the blocked
	// item is suppressed — a human has acknowledged it. A later change to the
	// blocking situation (a new closed PR, or a crash) produces a fresh signature
	// that no longer matches, so the item re-surfaces.
	BlockDismissed string
	// DraftDismissed holds the prKey of every draft PR the owner cleared from the
	// inbox by hand. Keyed per PR rather than on a signature, since the dismissal
	// is meant to outlive any change to the PR: it is what clears a card whose PR
	// the webhook can never speak for again.
	DraftDismissed map[string]bool
}

// build buckets the facts for owner (a users.id): questions, blocked and drafts from their own
// vessels; a draft in signedOff (signedOffDrafts) is left out.
func build(owner string, vessels []vesselFact, signedOff map[string]bool) Buckets {
	var b Buckets

	// The vessel list comes from an informer cache in map order, so rows would reshuffle on every poll.
	vessels = slices.SortedStableFunc(slices.Values(vessels), func(a, b vesselFact) int {
		return cmp.Or(b.Created.Compare(a.Created), cmp.Compare(a.Name, b.Name))
	})
	for _, v := range vessels {
		ownsIt := owner != "" && v.OwnerID == owner
		if ownsIt && v.Waiting {
			// The agent asked the owner something and can't proceed until they answer
			// — the board's "Needs you" question signal, which no other bucket covers.
			b.Questions = append(b.Questions, Item{
				Kind:      KindQuestion,
				Title:     v.Summary,
				Vessel:    v.Name,
				Reason:    v.WaitReason,
				UpdatedAt: rfc3339ptr(v.WaitAt),
			})
		}
		if ownsIt {
			// A dismissed block is suppressed only while the situation that produced
			// it is unchanged: dismissal stores the block signature, so a new closed
			// PR or a crash mints a different signature and the item returns.
			if reason, blocked := attention.OpenBlock(v.Phase, toPRs(v.PRs), v.BlockDismissed); blocked {
				it := Item{Kind: KindBlocked, Title: v.Summary, Vessel: v.Name, Reason: reason}
				if pr, ok := firstClosedPR(v.PRs); ok {
					it.Repo, it.Number, it.URL = pr.Repo, pr.Number, pr.URL
				}
				b.Blocked = append(b.Blocked, it)
			}
			// A draft PR the agent opened is parked on its author: Poseidon opens PRs
			// as drafts so the initiator reviews the change and marks it ready
			// themselves before code owners are asked — that flip is their sign-off.
			// Clearing the card by hand is the other way out, for a draft whose PR
			// no webhook will ever speak for again (see DraftPRDismissAnnotationPrefix).
			for _, pr := range openDraftPRs(v.PRs, signedOff, v.DraftDismissed) {
				b.DraftPRs = append(b.DraftPRs, Item{
					Kind:       KindDraftPR,
					Title:      v.Summary,
					Vessel:     v.Name,
					SessionKey: pr.SessionKey,
					Repo:       pr.Repo,
					Number:     pr.Number,
					URL:        pr.URL,
					Reason:     "draft — review and mark ready",
				})
			}
		}
	}

	sortByUpdatedDesc(b.Questions)
	return b
}

// prKey identifies one PR across the per-vessel mirror the facts come from and
// the provider's answer about it.
func prKey(repo string, number int) string {
	return fmt.Sprintf("%s#%d", repo, number)
}

func toPRs(prs []prFact) []attention.PR {
	out := make([]attention.PR, 0, len(prs))
	for _, pr := range prs {
		out = append(out, attention.PR{Repo: pr.Repo, Number: pr.Number, State: pr.State})
	}
	return out
}

func firstClosedPR(prs []prFact) (prFact, bool) {
	for _, pr := range prs {
		if strings.EqualFold(pr.State, "closed") {
			return pr, true
		}
	}
	return prFact{}, false
}

// openDraftPRs returns the open drafts not in signedOff (a sign-off or merge the mirror missed) or
// dismissed (cleared by hand, which signedOffDraftKeys skips too); either map may be nil.
func openDraftPRs(prs []prFact, signedOff, dismissed map[string]bool) []prFact {
	var out []prFact
	for _, pr := range prs {
		key := prKey(pr.Repo, pr.Number)
		if pr.Draft && strings.EqualFold(pr.State, "open") && !signedOff[key] && !dismissed[key] {
			out = append(out, pr)
		}
	}
	return out
}

func rfc3339(t time.Time) string { return moduleapi.InboxTime(t) }

func rfc3339ptr(t *time.Time) string {
	if t == nil {
		return ""
	}
	return rfc3339(*t)
}

func sortByUpdatedDesc(items []Item) { moduleapi.SortInboxItems(items) }

// gather collects the distilled facts from the listed vessels and the work records.
func (b *Service) gather(ctx context.Context, owner string, vessels *poseidonv1alpha1.VesselList) []vesselFact {
	// Business state (PRs) for the owner's vessels only — that's all the blocked and
	// draft buckets need, and it bounds the batch read.
	ownerNames := make([]string, 0, len(vessels.Items))
	for i := range vessels.Items {
		if owner != "" && vessels.Items[i].Spec.OwnerID == owner {
			ownerNames = append(ownerNames, vessels.Items[i].Name)
		}
	}
	var biz map[string]productitems.WorkRecord
	if b.items != nil {
		if m, err := b.items.WorkRecordByVessels(ctx, ownerNames); err != nil {
			slog.WarnContext(ctx, "inbox: read work records failed", "error", err)
		} else {
			biz = m
		}
	}

	facts := make([]vesselFact, 0, len(vessels.Items))
	for i := range vessels.Items {
		v := &vessels.Items[i]
		f := vesselFact{
			Name:           v.Name,
			Created:        v.ReadCreationTime(),
			OwnerID:        v.Spec.OwnerID,
			Summary:        v.DisplayTitle(),
			Phase:          string(v.Status.Phase),
			BlockDismissed: v.Annotations[vessel.BlockedDismissAnnotation],
			DraftDismissed: parseDraftDismissAnnotations(v.Annotations),
		}
		f.Waiting, f.WaitReason, f.WaitAt = attention.Waiting(v, v.Annotations[vessel.QuestionDismissAnnotation])
		if cb, ok := biz[v.Name]; ok {
			for _, pr := range cb.PRs {
				f.PRs = append(f.PRs, prFact{Repo: pr.Repo, Number: pr.Number, State: pr.State, Draft: pr.Draft, URL: pr.URL,
					SessionKey: pr.SessionKey})
			}
		}
		facts = append(facts, f)
	}
	return facts
}

func isTerminalPRState(state string) bool {
	return strings.EqualFold(state, "merged") || strings.EqualFold(state, "closed")
}

// signedOffDraftKeys returns the mirrored drafts resolve places merged, closed or ready, healing a missed
// webhook that would wedge the card for good; a PR still a draft, or one it cannot place, keeps it.
func signedOffDraftKeys(ctx context.Context, vessels []vesselFact, resolve moduleapi.PRResolver) map[string]bool {
	var refs []moduleapi.PRRef
	for _, v := range vessels {
		for _, pr := range openDraftPRs(v.PRs, nil, v.DraftDismissed) {
			refs = append(refs, moduleapi.PRRef{Repo: pr.Repo, Number: pr.Number})
		}
	}
	if len(refs) == 0 {
		return nil
	}
	placed := resolve(ctx, refs)
	var signedOff map[string]bool
	for _, v := range vessels {
		for _, pr := range openDraftPRs(v.PRs, nil, v.DraftDismissed) {
			st, found := placed[moduleapi.PRRef{Repo: pr.Repo, Number: pr.Number}]
			if !found {
				continue
			}
			if st.Draft && !isTerminalPRState(st.State) {
				continue // the cache agrees: still a draft, still owed a sign-off
			}
			if signedOff == nil {
				signedOff = map[string]bool{}
			}
			signedOff[prKey(pr.Repo, pr.Number)] = true
			// Debug, not Info: nothing here clears the mirrored row, so this repeats
			// on every poll of the inbox for as long as the stale card exists.
			slog.DebugContext(ctx, "inbox: suppressing draft card whose PR already moved on",
				"vessel", v.Name, "repo", pr.Repo, "number", pr.Number, "state", st.State, "draft", st.Draft)
		}
	}
	return signedOff
}

// signedOffDrafts is signedOffDraftKeys over the module that resolves PRs
// (moduleapi.VCSProvider.ResolvePRs) under the source timeout; without one the draft bucket trusts the mirror.
func (b *Service) signedOffDrafts(ctx context.Context, vessels []vesselFact) map[string]bool {
	if b.drafts == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, b.timeout)
	defer cancel()
	return signedOffDraftKeys(ctx, vessels, b.drafts)
}

// parseDraftDismissAnnotations collects the draft PRs the owner cleared from
// their inbox, keyed by prKey so the draft bucket can suppress them the same way
// it suppresses a signed-off one. The annotation key holds only a hash of
// (repo, number), so the readable "repo#number" in its value is what the key is
// recovered from; a value that isn't in that shape is ignored rather than
// guessed at.
func parseDraftDismissAnnotations(annotations map[string]string) map[string]bool {
	var out map[string]bool
	for k, val := range annotations {
		if !strings.HasPrefix(k, vessel.DraftPRDismissAnnotationPrefix) {
			continue
		}
		repo, num, ok := strings.Cut(val, "#")
		if !ok || repo == "" {
			continue
		}
		number, err := strconv.Atoi(num)
		if err != nil || number <= 0 {
			continue
		}
		if out == nil {
			out = map[string]bool{}
		}
		out[prKey(repo, number)] = true
	}
	return out
}

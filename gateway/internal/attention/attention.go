// Package attention decides when a session needs its owner — waiting on their answer or
// blocked — for the Inbox, the board's "Needs you", the session response and dismissals.
package attention

import (
	"fmt"
	"sort"
	"strings"
	"time"

	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"
)

// PR is the minimal pull-request shape the block rule needs. It lets the dismiss
// handler recompute the exact same signature the inbox derives.
type PR struct {
	Repo   string
	Number int
	State  string
}

// BlockState reports whether a session is blocked (its pod Failed, or every PR closed
// unmerged), why, and the signature a dismissal keys on, which changes with the situation.
func BlockState(phase string, prs []PR) (reason, signature string, blocked bool) {
	if phase == string(poseidonv1alpha1.VesselPhaseFailed) {
		return "session failed", "failed", true
	}
	if allPRsClosed(prs) {
		return "all PRs closed without merging", "closed:" + prSignature(prs), true
	}
	return "", "", false
}

// OpenBlock is BlockState minus the block the owner dismissed: what still asks for them.
func OpenBlock(phase string, prs []PR, dismissed string) (reason string, blocked bool) {
	reason, sig, blocked := BlockState(phase, prs)
	return reason, blocked && sig != dismissed
}

// allPRsClosed: at least one PR and every one closed unmerged; an open, merged or unknown
// one is forward progress, which a mixed set (closed beside merged) must not read as blocked.
func allPRsClosed(prs []PR) bool {
	if len(prs) == 0 {
		return false
	}
	for _, pr := range prs {
		if !strings.EqualFold(pr.State, "closed") {
			return false
		}
	}
	return true
}

// prSignature is a stable, order-independent fingerprint of a PR set, so the
// same closed PRs always dismiss to the same signature regardless of scan order.
func prSignature(prs []PR) string {
	keys := make([]string, 0, len(prs))
	for _, pr := range prs {
		keys = append(keys, fmt.Sprintf("%s#%d", pr.Repo, pr.Number))
	}
	sort.Strings(keys)
	return strings.Join(keys, ",")
}

// QuestionSignature is every pending question's ID, sorted, or for a mid-turn wait (which has
// no ID) its reason; empty when not waiting. A dismissal records it; see Waiting.
func QuestionSignature(v *poseidonv1alpha1.Vessel) string {
	if len(v.Status.PendingQuestions) > 0 {
		ids := make([]string, 0, len(v.Status.PendingQuestions))
		for _, q := range v.Status.PendingQuestions {
			ids = append(ids, q.ID)
		}
		sort.Strings(ids)
		return "q:" + strings.Join(ids, ",")
	}
	if v.Status.Phase == poseidonv1alpha1.VesselPhaseRunning {
		if _, reason, ok := v.AnyWaiting(); ok {
			return "w:" + reason
		}
	}
	return ""
}

// OpenQuestions is the pending questions minus those listed in dismissed, the
// QuestionSignature the owner last dismissed.
func OpenQuestions(v *poseidonv1alpha1.Vessel, dismissed string) []poseidonv1alpha1.VesselPendingQuestion {
	gone := map[string]bool{}
	if ids, ok := strings.CutPrefix(dismissed, "q:"); ok {
		for id := range strings.SplitSeq(ids, ",") {
			gone[id] = true
		}
	}
	var open []poseidonv1alpha1.VesselPendingQuestion
	for _, q := range v.Status.PendingQuestions {
		if !gone[q.ID] {
			open = append(open, q)
		}
	}
	return open
}

// Waiting reports the newest open dashboard question (it survives sleep, with its asked-at) or a
// Running pod waiting on AskUserQuestion / plan review (asked-at nil), after dismissed is applied.
func Waiting(v *poseidonv1alpha1.Vessel, dismissed string) (bool, string, *time.Time) {
	if len(v.Status.PendingQuestions) > 0 {
		// A pod parked on a dismissed question is still in its wait, not a new one.
		q, ok := LatestQuestion(v, dismissed)
		if !ok {
			return false, "", nil
		}
		reason := ""
		if len(q.Questions) > 0 {
			reason = q.Questions[0].Question
		}
		at := q.AskedAt.Time
		return true, reason, &at
	}
	// Any chat's wait counts.
	if v.Status.Phase == poseidonv1alpha1.VesselPhaseRunning {
		if _, reason, ok := v.AnyWaiting(); ok && "w:"+reason != dismissed {
			return true, reason, nil
		}
	}
	return false, "", nil
}

// LatestQuestion returns the most-recently-asked open question, so the inbox item's timestamp
// and chat reflect the newest ask when several are outstanding.
func LatestQuestion(v *poseidonv1alpha1.Vessel, dismissed string) (poseidonv1alpha1.VesselPendingQuestion, bool) {
	var best poseidonv1alpha1.VesselPendingQuestion
	found := false
	for _, q := range OpenQuestions(v, dismissed) {
		if !found || q.AskedAt.After(best.AskedAt.Time) {
			best, found = q, true
		}
	}
	return best, found
}

// Package prlink is core's provider-neutral pull-request tracking: which vessel opened
// which PR (the prs table), the work-state its PRs fold into, and waking it on PR events.
package prlink

import (
	"context"
	"strings"

	"github.com/RapidataAI/poseidon-core/gateway/internal/productitems"
	"github.com/RapidataAI/poseidon-core/gateway/internal/vessel"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
)

func providerMatches(a, b string) bool {
	return strings.EqualFold(strings.TrimSpace(a), strings.TrimSpace(b))
}

// isTerminal reports whether a PR has merged or closed.
func isTerminal(state string) bool {
	return state == moduleapi.PRStateMerged || state == moduleapi.PRStateClosed
}

// workStateFromPRs folds a vessel's PRs into its stage: review while any is open, done
// once all are terminal and one merged, else building; cur only while it tracks none.
func workStateFromPRs(cur moduleapi.WorkState, prs []productitems.PR) moduleapi.WorkState {
	if len(prs) == 0 {
		return cur
	}
	anyOpen, anyMerged := false, false
	for _, pr := range prs {
		switch pr.State {
		case moduleapi.PRStateMerged:
			anyMerged = true
		case moduleapi.PRStateClosed:
		default: // "open", or "" for a live PR no event has confirmed yet
			anyOpen = true
		}
	}
	switch {
	case anyOpen:
		return moduleapi.WorkReview
	case anyMerged:
		return moduleapi.WorkDone
	default:
		return moduleapi.WorkBuilding
	}
}

// chatPRs are the PRs of all that the chat sessionKey names opened.
func chatPRs(all []productitems.PR, sessionKey string) []moduleapi.PR {
	var out []moduleapi.PR
	for _, pr := range all {
		if pr.SessionKey == sessionKey {
			out = append(out, sessionPR(pr))
		}
	}
	return out
}

func sessionPR(pr productitems.PR) moduleapi.PR {
	return moduleapi.PR{Repo: pr.Repo, Number: pr.Number, State: pr.State, URL: pr.URL}
}

// ensurePR returns prs and a pointer to its (provider, repo, number) entry, appending one when absent.
func ensurePR(prs []productitems.PR, provider, repo string, number int) ([]productitems.PR, *productitems.PR) {
	provider = strings.TrimSpace(provider)
	for i := range prs {
		if providerMatches(prs[i].Provider, provider) && prs[i].Repo == repo && prs[i].Number == number {
			return prs, &prs[i]
		}
	}
	prs = append(prs, productitems.PR{Provider: provider, Repo: repo, Number: number})
	return prs, &prs[len(prs)-1]
}

// resolveEventPR returns the entry a lifecycle event names: by (provider, repo, number), else
// an unnumbered one on (provider, repo, branch), else a new one.
func resolveEventPR(prs []productitems.PR, provider, repo string, number int, branch string) ([]productitems.PR, *productitems.PR) {
	provider = strings.TrimSpace(provider)
	for i := range prs {
		if providerMatches(prs[i].Provider, provider) && prs[i].Repo == repo && prs[i].Number == number {
			return prs, &prs[i]
		}
	}
	if branch != "" {
		for i := range prs {
			if providerMatches(prs[i].Provider, provider) && prs[i].Repo == repo && prs[i].Number == 0 && prs[i].Branch == branch {
				return prs, &prs[i]
			}
		}
	}
	prs = append(prs, productitems.PR{Provider: provider})
	return prs, &prs[len(prs)-1]
}

// openPRByBranch returns the open PR on (provider, repo, branch), or nil.
func openPRByBranch(prs []productitems.PR, provider, repo, branch string) *productitems.PR {
	for i := range prs {
		if providerMatches(prs[i].Provider, provider) && prs[i].Repo == repo && prs[i].Branch == branch && prs[i].State == moduleapi.PRStateOpen {
			return &prs[i]
		}
	}
	return nil
}

// Candidate is a vessel and the PRs it tracks.
type Candidate struct {
	Name string
	PRs  []productitems.PR
}

// Candidates lists every vessel tracking a PR in repo.
func Candidates(ctx context.Context, router *vessel.Router, repo string) ([]Candidate, error) {
	if router == nil || router.Items == nil {
		return nil, nil
	}
	rows, err := router.Items.VesselsByRepo(ctx, repo)
	if err != nil {
		return nil, err
	}
	out := make([]Candidate, 0, len(rows))
	for _, r := range rows {
		out = append(out, Candidate{Name: r.Name, PRs: r.PRs})
	}
	return out, nil
}

// Target is the vessel, and the chat in it, that opened a PR; zero when none did.
type Target struct {
	Vessel     string
	SessionKey string // "" is the vessel's default chat
	State      string // the PR's last tracked state; "" until an event confirmed it
}

// MatchTarget finds the owner of (provider, repo, number) among cands, a server-verified link first.
func MatchTarget(cands []Candidate, provider, repo string, number int) Target {
	var claimed Target
	for _, c := range cands {
		for _, pr := range c.PRs {
			if !providerMatches(pr.Provider, provider) || pr.Repo != repo || pr.Number != number {
				continue
			}
			if pr.Verified {
				return Target{Vessel: c.Name, SessionKey: pr.SessionKey, State: pr.State}
			}
			if claimed.Vessel == "" {
				claimed = Target{Vessel: c.Name, SessionKey: pr.SessionKey, State: pr.State}
			}
		}
	}
	return claimed
}

// findVesselForPR matches a lifecycle event by (provider, repo, number), else by an unnumbered PR on its branch.
func findVesselForPR(cands []Candidate, ev moduleapi.PREvent) string {
	if m := MatchTarget(cands, ev.Provider, ev.Repo, ev.Number).Vessel; m != "" {
		return m
	}
	if ev.Branch != "" {
		for _, c := range cands {
			for _, pr := range c.PRs {
				if providerMatches(pr.Provider, ev.Provider) && pr.Repo == ev.Repo && pr.Number == 0 && pr.Branch == ev.Branch {
					return c.Name
				}
			}
		}
	}
	return ""
}

// findVesselForPush matches a push to the open PR on its branch; a push after a merge or close is nobody's.
func findVesselForPush(cands []Candidate, ev moduleapi.PushEvent) string {
	for _, c := range cands {
		for _, pr := range c.PRs {
			if providerMatches(pr.Provider, ev.Provider) && pr.Repo == ev.Repo && pr.Branch == ev.Branch && pr.State == moduleapi.PRStateOpen {
				return c.Name
			}
		}
	}
	return ""
}

// Tracked lists every PR of the vessels q picks, filtered by q.Provider when set.
func Tracked(ctx context.Context, router *vessel.Router, q moduleapi.TrackedPRQuery) ([]moduleapi.TrackedPR, error) {
	var rows []productitems.VesselPRs
	var err error
	switch {
	case q.Repo != "":
		rows, err = router.Items.VesselsByRepo(ctx, q.Repo)
	case q.Unmerged:
		rows, err = router.Items.VesselsWithUnmergedPRs(ctx)
	case q.OutsideOrg != "":
		rows, err = router.Items.VesselsWithUnmergedPRsOutsideOrg(ctx, q.OutsideOrg)
	case q.Vessel != "":
		var prs []productitems.PR
		prs, err = router.Items.PRsByVessel(ctx, q.Vessel)
		rows = []productitems.VesselPRs{{Name: q.Vessel, PRs: prs}}
	}
	if err != nil {
		return nil, err
	}
	var out []moduleapi.TrackedPR
	for _, r := range rows {
		for _, pr := range r.PRs {
			if q.Provider != "" && !providerMatches(pr.Provider, q.Provider) {
				continue
			}
			out = append(out, moduleapi.TrackedPR{
				Provider: pr.Provider, Vessel: r.Name, SessionKey: pr.SessionKey, Repo: pr.Repo, Number: pr.Number,
				Branch: pr.Branch, HeadSHA: pr.HeadSHA, State: pr.State, Draft: pr.Draft, URL: pr.URL, Verified: pr.Verified,
			})
		}
	}
	return out, nil
}

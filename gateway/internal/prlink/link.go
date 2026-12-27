package prlink

import (
	"context"
	"errors"
	"log/slog"
	"regexp"
	"strings"

	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"
	"github.com/RapidataAI/poseidon-core/gateway/internal/attention"
	"github.com/RapidataAI/poseidon-core/gateway/internal/productitems"
	"github.com/RapidataAI/poseidon-core/gateway/internal/vessel"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
)

// Request is a PR a vessel opened or reported.
type Request struct {
	Provider   string // provider id ("" for legacy/unqualified)
	Repo       string // "owner/name" or subgroup path
	Branch     string
	Number     int
	URL        string
	Draft      bool
	SessionKey string // the chat that opened it; "" is the vessel's default chat
	Verified   bool   // true for server-verified opens; false for self-reported /agent/pr hooks
	WaitsFor   []moduleapi.PRWait
}

// LinkedPublisher hears every PR LinkVessel links; *vcsbus.Bus is one.
type LinkedPublisher interface {
	PublishPRLinked(ctx context.Context, ev moduleapi.PRLinked) error
	PublishPRWaits(ctx context.Context, ev moduleapi.PRLinked) error
	RecordedPublisher
}

// RecordedPublisher hears every PR state core records on a chat; *vcsbus.Bus is one.
type RecordedPublisher interface {
	PublishPRRecorded(ctx context.Context, ev moduleapi.PRRecorded) error
}

// LinkVessel records a PR v opened on its PR set, re-derives its work-state and tells linked (nil: nobody).
// A subscriber's failure is only logged; the error is the PR's WaitsFor going unrecorded.
func LinkVessel(ctx context.Context, router *vessel.Router, linked LinkedPublisher, v *poseidonv1alpha1.Vessel, req Request) error {
	router.MirrorVesselCR(ctx, v)

	var ref *productitems.PR
	var was string
	var all []productitems.PR
	var next moduleapi.WorkState
	err := router.UpdatePRs(ctx, v.Name, func(prs []productitems.PR, cur moduleapi.WorkState) ([]productitems.PR, moduleapi.WorkState, error) {
		prs, ref, was, next = applyLinkVessel(prs, cur, req)
		all = prs
		return prs, next, nil
	})
	if err != nil {
		slog.WarnContext(ctx, "pr: persist tracked PRs failed", "vessel", v.Name, "err", err)
		return err
	}

	var waitsErr error
	if linked != nil {
		ev := moduleapi.PRLinked{
			Provider: ref.Provider, Vessel: v.Name, SessionKey: ref.SessionKey, Repo: req.Repo, Branch: ref.Branch,
			Number: req.Number, URL: ref.URL, Verified: req.Verified, WaitsFor: req.WaitsFor,
		}
		if err := linked.PublishPRLinked(ctx, ev); err != nil {
			slog.WarnContext(ctx, "pr: a PR-linked subscriber failed", "repo", req.Repo, "number", req.Number, "err", err)
		}
		if waitsErr = linked.PublishPRWaits(ctx, ev); waitsErr != nil {
			slog.WarnContext(ctx, "pr: the merge order went unrecorded", "repo", req.Repo, "number", req.Number, "err", waitsErr)
		}
		publishRecorded(ctx, linked, v.Name, *ref, was, all)
	}

	slog.InfoContext(ctx, "pr: linked PR to vessel",
		"vessel", v.Name, "session", ref.SessionKey,
		"provider", ref.Provider, "repo", req.Repo, "number", req.Number, "verified", ref.Verified, "workState", next)
	return waitsErr
}

// LinkPR advances the vessel that owns a PR as it opens, merges or closes and tells recorded.
// onMerged (nil: skipped) runs once per PR on its edge into merged, after both.
func LinkPR(router *vessel.Router, sessionBaseDomain string, recorded RecordedPublisher, onMerged MergedNotifier) func(context.Context, moduleapi.PREvent) error {
	return func(ctx context.Context, ev moduleapi.PREvent) error {
		cands, err := Candidates(ctx, router, ev.Repo)
		if err != nil {
			return err
		}
		metaOnly := isPRMetaOnlyAction(ev.Action)
		match := findVesselForPR(cands, ev)
		if match == "" && !metaOnly {
			if name := vesselFromSessionMarker(ev.Body, sessionBaseDomain); name != "" {
				if v, err := router.VesselByName(ctx, name); err == nil && v != nil {
					if canRecoverSessionMarker(ev, v.Spec.OwnerID) {
						slog.InfoContext(ctx, "pr-webhook: recovered orphaned PR link from session marker",
							"provider", ev.Provider, "repo", ev.Repo, "number", ev.Number, "vessel", name)
						router.MirrorVesselCR(ctx, v)
						match = name
					} else {
						slog.WarnContext(ctx, "pr-webhook: rejected session-marker recovery for untrusted or non-owner PR",
							"provider", ev.Provider, "repo", ev.Repo, "number", ev.Number, "vessel", name,
							"author", ev.Author, "trusted", ev.AuthorTrusted)
					}
				}
			}
		}
		if match == "" {
			if !metaOnly && isTerminal(ev.State()) && onMerged != nil {
				watchers, werr := ConsumeWatchers(ctx, router, ev.Provider, ev.Repo, ev.Number, Target{})
				if werr != nil {
					slog.WarnContext(ctx, "pr-webhook: consume PR watches failed",
						"provider", ev.Provider, "repo", ev.Repo, "number", ev.Number, "err", werr)
				} else if len(watchers) > 0 {
					onMerged(ctx, Merged{
						PR: productitems.PR{
							Provider: ev.Provider, Repo: ev.Repo, Number: ev.Number,
							URL: ev.URL, State: ev.State(),
						},
						Watchers: watchers,
						Closed:   ev.State() == moduleapi.PRStateClosed,
					})
				}
			}
			slog.InfoContext(ctx, "pr-webhook: no linked vessel for PR",
				"provider", ev.Provider, "repo", ev.Repo, "number", ev.Number, "action", ev.Action)
			return nil
		}

		var ref *productitems.PR
		var was string
		var all []productitems.PR
		var next moduleapi.WorkState
		err = router.UpdatePRs(ctx, match, func(prs []productitems.PR, cur moduleapi.WorkState) ([]productitems.PR, moduleapi.WorkState, error) {
			prs, ref, was, next = applyLinkPREvent(prs, cur, ev)
			all = prs
			return prs, next, nil
		})
		if err != nil {
			return err
		}
		if metaOnly {
			return nil
		}
		slog.InfoContext(ctx, "pr-webhook: advanced vessel work-state",
			"vessel", match, "provider", ev.Provider, "repo", ev.Repo, "number", ev.Number,
			"action", ev.Action, "workState", next)
		if recorded != nil {
			publishRecorded(ctx, recorded, match, *ref, was, all)
		}
		if ref.State == moduleapi.PRStateClosed && was != moduleapi.PRStateClosed {
			dismissOwnClose(ctx, router, match, ev.ClosedByID, all)
		}
		ownerTarget := Target{Vessel: match, SessionKey: ref.SessionKey}
		var watchers []productitems.PRWatch
		if isTerminal(ref.State) {
			var werr error
			watchers, werr = ConsumeWatchers(ctx, router, ev.Provider, ev.Repo, ev.Number, ownerTarget)
			if werr != nil {
				slog.WarnContext(ctx, "pr-webhook: consume PR watches failed",
					"provider", ev.Provider, "repo", ev.Repo, "number", ev.Number, "err", werr)
			}
		}
		if onMerged != nil {
			ownerMerged := ref.State == moduleapi.PRStateMerged && was != moduleapi.PRStateMerged
			if ownerMerged {
				onMerged(ctx, Merged{
					VesselName:  match,
					SessionKey:  ref.SessionKey,
					Owner:       ownerTarget,
					PR:          *ref,
					FeatureDone: next == moduleapi.WorkDone,
					Settled:     moduleapi.Settled(chatPRs(all, ref.SessionKey)),
					Watchers:    watchers,
				})
			} else if len(watchers) > 0 {
				onMerged(ctx, Merged{
					Owner:    ownerTarget,
					PR:       *ref,
					Watchers: watchers,
					Closed:   ref.State == moduleapi.PRStateClosed,
				})
			}
		}
		return nil
	}
}

func applyLinkVessel(prs []productitems.PR, cur moduleapi.WorkState, req Request) ([]productitems.PR, *productitems.PR, string, moduleapi.WorkState) {
	prs, ref := ensurePR(prs, req.Provider, req.Repo, req.Number)
	was := ref.State
	canMutate := req.Verified || !ref.Verified
	// An unverified /agent/pr hook must not overwrite a server-verified PR's identity fields.
	if canMutate {
		if b := strings.TrimSpace(req.Branch); b != "" {
			ref.Branch = b
		}
		if u := strings.TrimSpace(req.URL); u != "" {
			ref.URL = u
		}
		// An empty key is the default chat and must not erase a key a late duplicate omits.
		if sessionKey := strings.TrimSpace(req.SessionKey); sessionKey != "" {
			ref.SessionKey = sessionKey
		}
	}
	// A late unverified hook must not downgrade a server-verified PR link.
	ref.Verified = ref.Verified || req.Verified
	// A late hook re-fire must not reopen a PR already recorded merged or closed.
	if !isTerminal(ref.State) {
		ref.State = moduleapi.PRStateOpen
		if canMutate {
			ref.Draft = req.Draft
		}
	}
	return prs, ref, was, workStateFromPRs(cur, prs)
}

func isPRMetaOnlyAction(action string) bool {
	return action == "synchronize" || action == "edited" || action == "converted_to_draft"
}

func applyLinkPREvent(prs []productitems.PR, cur moduleapi.WorkState, ev moduleapi.PREvent) ([]productitems.PR, *productitems.PR, string, moduleapi.WorkState) {
	prs, ref := resolveEventPR(prs, ev.Provider, ev.Repo, ev.Number, ev.Branch)
	was := ref.State
	if ref.Provider == "" && strings.TrimSpace(ev.Provider) != "" {
		ref.Provider = strings.TrimSpace(ev.Provider)
	}
	ref.Repo = ev.Repo
	ref.Number = ev.Number
	if ev.Branch != "" {
		ref.Branch = ev.Branch
	}
	if ev.URL != "" {
		ref.URL = ev.URL
	}
	if isPRMetaOnlyAction(ev.Action) {
		if !isTerminal(ref.State) {
			if ev.HeadSHA != "" {
				ref.HeadSHA = ev.HeadSHA
			}
			if ev.Action == "converted_to_draft" {
				ref.Draft = true
			}
		}
		return prs, ref, was, ""
	}
	ref.State = ev.State()
	// The event's draft flag wins both ways: ready_for_review is the sign-off clearing it.
	ref.Draft = ev.Draft
	if ev.HeadSHA != "" {
		ref.HeadSHA = ev.HeadSHA
	}
	return prs, ref, was, workStateFromPRs(cur, prs)
}

// dismissOwnClose clears the dead end a close leaves when the vessel's owner closed the PR themselves.
func dismissOwnClose(ctx context.Context, router *vessel.Router, name, closedByID string, prs []productitems.PR) {
	if closedByID == "" {
		return
	}
	block := make([]attention.PR, 0, len(prs))
	for _, pr := range prs {
		block = append(block, attention.PR{Repo: pr.Repo, Number: pr.Number, State: pr.State})
	}
	if _, sig, blocked := attention.BlockState("", block); blocked {
		if err := router.DismissBlock(ctx, name, closedByID, sig); err != nil {
			slog.WarnContext(ctx, "pr-webhook: dismissing owner's own close failed", "vessel", name, "err", err)
		}
	}
}

// canRecoverSessionMarker authorizes PR body-marker attachment only for a trusted author who owns the vessel.
func canRecoverSessionMarker(ev moduleapi.PREvent, vesselOwnerID string) bool {
	return ev.AuthorTrusted && ev.AuthorID != "" && ev.AuthorID == vesselOwnerID
}

// sessionURL is deliberately loose: vesselFromSessionMarker's caller verifies the name.
var sessionURL = regexp.MustCompile(`https?://([A-Za-z0-9.-]+)((?:/[A-Za-z0-9._~-]+)*)`)

// vesselFromSessionMarker reads the vessel out of a PR body's `🔗 Session` link.
func vesselFromSessionMarker(body, baseDomain string) string {
	if body == "" || baseDomain == "" {
		return ""
	}
	suffix := "." + baseDomain
	for _, m := range sessionURL.FindAllStringSubmatch(body, -1) {
		host, path := m[1], m[2]
		if host == baseDomain {
			if name := vesselFromChatPath(path); name != "" {
				return name
			}
			continue
		}
		if !strings.HasSuffix(host, suffix) {
			continue
		}
		prefix := strings.TrimSuffix(host, suffix)
		if prefix == "" {
			continue
		}
		labels := strings.Split(prefix, ".")
		if name := labels[len(labels)-1]; name != "" {
			return name
		}
	}
	return ""
}

func vesselFromChatPath(path string) string {
	rest, ok := strings.CutPrefix(path, "/chat/")
	if !ok {
		return ""
	}
	name, _, _ := strings.Cut(rest, "/")
	return name
}

// LinkPush records a pushed commit as the head of the open PR on that branch.
func LinkPush(router *vessel.Router) func(context.Context, moduleapi.PushEvent) error {
	return func(ctx context.Context, ev moduleapi.PushEvent) error {
		if ev.Repo == "" || ev.Branch == "" || ev.SHA == "" {
			return nil
		}
		cands, err := Candidates(ctx, router, ev.Repo)
		if err != nil {
			return err
		}
		match := findVesselForPush(cands, ev)
		if match == "" {
			slog.DebugContext(ctx, "push-webhook: no open PR for branch",
				"provider", ev.Provider, "repo", ev.Repo, "branch", ev.Branch)
			return nil
		}
		moved := false
		err = router.UpdatePRs(ctx, match, func(prs []productitems.PR, cur moduleapi.WorkState) ([]productitems.PR, moduleapi.WorkState, error) {
			ref := openPRByBranch(prs, ev.Provider, ev.Repo, ev.Branch)
			if ref == nil || ref.HeadSHA == ev.SHA {
				return prs, "", nil
			}
			ref.HeadSHA = ev.SHA
			moved = true
			return prs, "", nil
		})
		if err != nil || !moved {
			return err
		}
		slog.InfoContext(ctx, "push-webhook: updated PR head SHA",
			"vessel", match, "provider", ev.Provider, "repo", ev.Repo, "branch", ev.Branch, "sha", ev.SHA)
		return nil
	}
}

// LinkSpawned links a vessel spawned onto an existing PR to it, so later events reach that vessel.
func LinkSpawned(ctx context.Context, router *vessel.Router, provider, vesselName, repo string, number int, url string) error {
	if number <= 0 || strings.TrimSpace(repo) == "" {
		return nil
	}
	err := router.UpdatePRs(ctx, vesselName, func(prs []productitems.PR, cur moduleapi.WorkState) ([]productitems.PR, moduleapi.WorkState, error) {
		prs, ref := ensurePR(prs, provider, repo, number)
		ref.Verified = true
		if u := strings.TrimSpace(url); u != "" {
			ref.URL = u
		}
		// Never downgrade an entry a racing event already recorded merged or closed.
		if !isTerminal(ref.State) {
			ref.State = moduleapi.PRStateOpen
		}
		return prs, workStateFromPRs(cur, prs), nil
	})
	return err
}

// publishRecorded tells recorded the state of pr, which was was, on the chat that opened it.
func publishRecorded(ctx context.Context, recorded RecordedPublisher, vesselName string, pr productitems.PR, was string, all []productitems.PR) {
	ev := moduleapi.PRRecorded{
		Chat: moduleapi.ChatRef{Vessel: vesselName, SessionKey: pr.SessionKey},
		PR:   sessionPR(pr), Was: was, PRs: chatPRs(all, pr.SessionKey),
	}
	if err := recorded.PublishPRRecorded(ctx, ev); err != nil {
		slog.WarnContext(ctx, "pr: a PR-recorded subscriber failed", "repo", pr.Repo, "number", pr.Number, "err", err)
	}
}

// PRUpdater rewrites a vessel's PR set; *vessel.Router is one.
type PRUpdater interface {
	UpdatePRs(ctx context.Context, name string, fn func([]productitems.PR, moduleapi.WorkState) ([]productitems.PR, moduleapi.WorkState, error)) error
}

// Unlink drops (provider, repo, number) from vesselName's PRs and re-derives its work-state.
// An empty provider matches any provider; a non-empty sessionKey only matches that chat.
func Unlink(ctx context.Context, u PRUpdater, vesselName, sessionKey, provider, repo string, number int) (found bool, err error) {
	err = u.UpdatePRs(ctx, vesselName, func(prs []productitems.PR, cur moduleapi.WorkState) ([]productitems.PR, moduleapi.WorkState, error) {
		kept := prs[:0:0]
		for _, pr := range prs {
			if (provider == "" || providerMatches(pr.Provider, provider)) && pr.Repo == repo && pr.Number == number && (sessionKey == "" || pr.SessionKey == sessionKey) {
				found = true
				continue
			}
			kept = append(kept, pr)
		}
		if !found {
			return prs, "", nil
		}
		// With no PR left, review has nothing to wait on.
		if len(kept) == 0 && cur == moduleapi.WorkReview {
			return kept, moduleapi.WorkBuilding, nil
		}
		return kept, workStateFromPRs(cur, kept), nil
	})
	if errors.Is(err, productitems.ErrVesselNotMirrored) {
		return false, nil
	}
	if err == nil && found {
		slog.InfoContext(ctx, "pr: unlinked PR from vessel", "vessel", vesselName, "session", sessionKey, "provider", provider, "repo", repo, "number", number)
	}
	return found, err
}

package prlink

import (
	"context"
	"fmt"
	"log/slog"
	"strings"

	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"
	"github.com/RapidataAI/poseidon-core/gateway/internal/productitems"
	"github.com/RapidataAI/poseidon-core/gateway/internal/vessel"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
)

// Openings of watcher prompts injected on PR events; isCoreRelayEcho drops transcript turns starting with one.
const (
	WatchedReviewPostedOpening  = "A new review was just posted on a PR you are watching."
	WatchedCommentPostedOpening = "A new comment was just posted on a PR you are watching."
	WatchedMergedOpening        = "A PR you are watching was just merged."
	WatchedClosedOpening        = "A PR you are watching was just closed without merging."
)

// WatchRequest is a session subscribing to wake-ups for a PR it did not open.
type WatchRequest struct {
	Provider   string
	Repo       string
	Number     int
	URL        string
	SessionKey string
}

// WatchResult reports what WatchVessel recorded.
type WatchResult struct {
	Watching     bool
	AlreadyOwner bool
	URL          string
}

// WatchVessel subscribes v (and req.SessionKey) to wake-ups for a PR without claiming ownership.
func WatchVessel(ctx context.Context, router *vessel.Router, linked LinkedPublisher, v *poseidonv1alpha1.Vessel, req WatchRequest) (WatchResult, error) {
	if router == nil || router.Items == nil {
		return WatchResult{}, nil
	}
	provider := strings.TrimSpace(req.Provider)
	repo := strings.TrimSpace(req.Repo)
	sessionKey := strings.TrimSpace(req.SessionKey)
	url := strings.TrimSpace(req.URL)

	cands, err := Candidates(ctx, router, repo)
	if err != nil {
		return WatchResult{}, err
	}
	if url == "" {
		url = findTrackedPRURL(cands, provider, repo, req.Number)
	}
	owner := MatchTarget(cands, provider, repo, req.Number)
	if owner.Vessel == v.Name && owner.SessionKey == sessionKey {
		return WatchResult{AlreadyOwner: true, URL: url}, nil
	}

	if v.Spec.OwnerID != "" {
		if err := router.Items.HostVessel(ctx, v.Name, v.Spec.OwnerID); err != nil {
			slog.WarnContext(ctx, "pr-watch: host vessel failed", "vessel", v.Name, "err", err)
			return WatchResult{}, err
		}
	}
	if err := router.Items.WatchPR(ctx, productitems.PRWatch{
		Vessel:     v.Name,
		SessionKey: sessionKey,
		Provider:   provider,
		Repo:       repo,
		Number:     req.Number,
		URL:        url,
	}); err != nil {
		slog.WarnContext(ctx, "pr-watch: persist watch failed", "vessel", v.Name, "repo", repo, "number", req.Number, "err", err)
		return WatchResult{}, err
	}

	if linked != nil {
		if err := linked.PublishPRLinked(ctx, moduleapi.PRLinked{
			Provider: provider, Vessel: v.Name, Repo: repo, Number: req.Number, URL: url, Verified: false,
		}); err != nil {
			slog.WarnContext(ctx, "pr-watch: a PR-linked subscriber failed", "repo", repo, "number", req.Number, "err", err)
		}
	}

	slog.InfoContext(ctx, "pr-watch: subscribed session to PR",
		"vessel", v.Name, "session", sessionKey, "provider", provider, "repo", repo, "number", req.Number)
	return WatchResult{Watching: true, URL: url}, nil
}

// UnwatchVessel removes a session's watch on (provider, repo, number).
func UnwatchVessel(ctx context.Context, router *vessel.Router, vesselName, sessionKey, provider, repo string, number int) (bool, error) {
	if router == nil || router.Items == nil {
		return false, nil
	}
	found, err := router.Items.UnwatchPR(ctx, vesselName, sessionKey, provider, repo, number)
	if err == nil && found {
		slog.InfoContext(ctx, "pr-watch: unsubscribed session from PR",
			"vessel", vesselName, "session", sessionKey, "provider", provider, "repo", repo, "number", number)
	}
	return found, err
}

// Watchers lists every active session watching (provider, repo, number), excluding exclude.
func Watchers(ctx context.Context, router *vessel.Router, provider, repo string, number int, exclude Target) ([]productitems.PRWatch, error) {
	if router == nil || router.Items == nil {
		return nil, nil
	}
	rows, err := router.Items.PRWatchesByPR(ctx, provider, repo, number)
	if err != nil {
		return nil, err
	}
	return filterOutTarget(rows, exclude), nil
}

// ConsumeWatchers atomically deletes and returns every active watcher of (provider, repo, number), excluding exclude.
func ConsumeWatchers(ctx context.Context, router *vessel.Router, provider, repo string, number int, exclude Target) ([]productitems.PRWatch, error) {
	if router == nil || router.Items == nil {
		return nil, nil
	}
	rows, err := router.Items.ConsumePRWatchesByPR(ctx, provider, repo, number)
	if err != nil {
		return nil, err
	}
	return filterOutTarget(rows, exclude), nil
}

func filterOutTarget(rows []productitems.PRWatch, exclude Target) []productitems.PRWatch {
	if exclude.Vessel == "" || len(rows) == 0 {
		return rows
	}
	out := make([]productitems.PRWatch, 0, len(rows))
	for _, w := range rows {
		if w.Vessel == exclude.Vessel && w.SessionKey == exclude.SessionKey {
			continue
		}
		out = append(out, w)
	}
	return out
}

func findTrackedPRURL(cands []Candidate, provider, repo string, number int) string {
	for _, c := range cands {
		for _, pr := range c.PRs {
			if providerMatches(pr.Provider, provider) && strings.EqualFold(pr.Repo, repo) && pr.Number == number && strings.TrimSpace(pr.URL) != "" {
				return strings.TrimSpace(pr.URL)
			}
		}
	}
	return ""
}

// FormatSessionRef renders a vessel/session and its owner contact for coordination lines in prompts.
func FormatSessionRef(vesselName, sessionKey, ownerName, ownerEmail string) string {
	ref := strings.TrimSpace(vesselName)
	if sk := strings.TrimSpace(sessionKey); sk != "" && sk != ref {
		ref += "/" + sk
	}
	contact := strings.TrimSpace(ownerEmail)
	if contact == "" {
		contact = strings.TrimSpace(ownerName)
	}
	if contact != "" {
		return fmt.Sprintf("%s (%s)", ref, contact)
	}
	return ref
}

// LookupOwnerContact returns the email and display name of vesselName's owner, best-effort.
func LookupOwnerContact(ctx context.Context, router *vessel.Router, vesselName string) (email, name string) {
	if router == nil || router.Items == nil || strings.TrimSpace(vesselName) == "" {
		return "", ""
	}
	email, name, _ = router.Items.VesselOwnerContact(ctx, vesselName)
	return email, name
}

// FormatWatcherParticipants returns the PR owner and other-watchers lines for self's wake-up prompt.
func FormatWatcherParticipants(owner Target, ownerEmail, ownerName string, watchers []productitems.PRWatch, self productitems.PRWatch) string {
	var b strings.Builder
	if owner.Vessel != "" {
		fmt.Fprintf(&b, "PR owner session: %s\n", FormatSessionRef(owner.Vessel, owner.SessionKey, ownerName, ownerEmail))
	} else {
		b.WriteString("PR owner session: none (opened outside Poseidon)\n")
	}
	others := make([]string, 0, len(watchers))
	for _, w := range watchers {
		if w.Vessel == self.Vessel && w.SessionKey == self.SessionKey {
			continue
		}
		others = append(others, FormatSessionRef(w.Vessel, w.SessionKey, w.OwnerName, w.OwnerEmail))
	}
	if len(others) > 0 {
		fmt.Fprintf(&b, "Other watchers: %s\n", strings.Join(others, ", "))
	} else {
		b.WriteString("Other watchers: none\n")
	}
	return b.String()
}

// FormatOwnerWatchers returns an "Also watching this PR:" line for the PR owner when watchers exist.
func FormatOwnerWatchers(watchers []productitems.PRWatch) string {
	if len(watchers) == 0 {
		return ""
	}
	names := make([]string, 0, len(watchers))
	for _, w := range watchers {
		names = append(names, FormatSessionRef(w.Vessel, w.SessionKey, w.OwnerName, w.OwnerEmail))
	}
	return fmt.Sprintf("Also watching this PR: %s\n", strings.Join(names, ", "))
}

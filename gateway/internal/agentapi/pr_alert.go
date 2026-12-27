package agentapi

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"

	"sigs.k8s.io/controller-runtime/pkg/client"

	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"
	"github.com/RapidataAI/poseidon-core/gateway/internal/chatstore"
	"github.com/RapidataAI/poseidon-core/gateway/internal/extpoints"
	"github.com/RapidataAI/poseidon-core/gateway/internal/prlink"
	"github.com/RapidataAI/poseidon-core/gateway/internal/productitems"
	"github.com/RapidataAI/poseidon-core/gateway/internal/vessel"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
)

const (
	maxAutoFixAttempts        = 3
	autofixPromptSource       = "autofix"
	watchedAlertPromptOpening = "Watched PR health check:"
)

// AlertPRProblem is core's moduleapi.VCSProvider.Alert: it wakes the owning chat with a fix prompt when
// ClaimFix grants one, notifies any watching sessions, and holds while the owner works.
func AlertPRProblem(router *vessel.Router, channels *extpoints.Channels, chatStore *chatstore.Store, hints moduleapi.PRHintsFunc) func(context.Context, moduleapi.PRAlert) error {
	return func(ctx context.Context, ev moduleapi.PRAlert) error {
		if strings.TrimSpace(ev.Provider) == "" {
			return fmt.Errorf("pr-alert: %s#%d (%s) names no provider, so no vessel can own it", ev.Repo, ev.Number, ev.Kind)
		}
		candidates, err := prlink.Candidates(ctx, router, ev.Repo)
		if err != nil {
			return err
		}
		target := prlink.MatchTarget(candidates, ev.Provider, ev.Repo, ev.Number)
		watchers, err := prlink.Watchers(ctx, router, ev.Provider, ev.Repo, ev.Number, target)
		if err != nil {
			return err
		}
		if target.Vessel == "" && len(watchers) == 0 {
			slog.Debug("pr-alert: no owning or watching vessel, skipping", "provider", ev.Provider, "repo", ev.Repo, "number", ev.Number, "kind", ev.Kind)
			return nil
		}
		if target.Vessel != "" && (target.State == moduleapi.PRStateMerged || target.State == moduleapi.PRStateClosed) {
			slog.Debug("pr-alert: PR no longer open, skipping", "provider", ev.Provider, "repo", ev.Repo, "number", ev.Number, "kind", ev.Kind)
			return nil
		}
		ownerActive := target.Vessel != "" && !ownerPaused(ctx, router, target.Vessel)
		if target.Vessel != "" && !ownerActive {
			slog.Info("pr-alert: skipped owner during maintenance", "vessel", target.Vessel, "repo", ev.Repo,
				"number", ev.Number, "kind", ev.Kind)
		}
		if ev.Kind == moduleapi.PRAlertCIPassed {
			return notifyCIPassed(ctx, router, channels, chatStore, target, ownerActive, watchers, ev)
		}
		if ownerActive && holdWhileChatWorks(ctx, router, target, ev) {
			return ev.Hold(ctx)
		}

		var errs []error
		if ownerActive {
			outcome, attempt := decideAndDriveAutoFix(ctx, router, target, ev, hints, prlink.FormatOwnerWatchers(watchers))
			slog.Info("pr-alert: notifying owner of PR problem",
				"vessel", target.Vessel, "session", target.SessionKey,
				"repo", ev.Repo, "number", ev.Number, "kind", ev.Kind, "outcome", outcome, "attempt", attempt)

			note := prAlertNote{outcome: outcome, attempt: attempt}
			if chatStore != nil {
				prlink.RecordEvent(ctx, chatStore, target.Vessel, target.SessionKey, buildPRProblemEventText(ev, note), "")
			}
			if perr := pingChatForPR(ctx, router, channels, chatStore, target.Vessel, target.SessionKey, buildPRProblemEventText(ev, note), buildPRProblemChatText(ev, note)); perr != nil {
				errs = append(errs, perr)
			}
		}
		if werr := notifyWatchersOfProblem(ctx, router, channels, chatStore, hints, target, watchers, ev); werr != nil {
			errs = append(errs, werr)
		}
		return errors.Join(errs...)
	}
}

func notifyCIPassed(
	ctx context.Context, router *vessel.Router, channels *extpoints.Channels, chatStore *chatstore.Store,
	target prlink.Target, ownerActive bool, watchers []productitems.PRWatch, ev moduleapi.PRAlert,
) error {
	var errs []error
	if ownerActive {
		slog.Info("pr-alert: noting CI passed", "vessel", target.Vessel, "session", target.SessionKey,
			"repo", ev.Repo, "number", ev.Number)
		if chatStore != nil {
			prlink.RecordEvent(ctx, chatStore, target.Vessel, target.SessionKey, buildPRPassedEventText(ev), "")
		}
		if perr := pingChatForPR(ctx, router, channels, chatStore, target.Vessel, target.SessionKey, buildPRPassedEventText(ev), buildPRPassedChatText(ev)); perr != nil {
			errs = append(errs, perr)
		}
	}
	for _, w := range watchers {
		if ownerPaused(ctx, router, w.Vessel) {
			continue
		}
		if chatStore != nil {
			prlink.RecordEvent(ctx, chatStore, w.Vessel, w.SessionKey, buildPRPassedEventText(ev), "")
		}
		if perr := pingChatForPR(ctx, router, channels, chatStore, w.Vessel, w.SessionKey, buildPRPassedEventText(ev), buildPRPassedChatText(ev)); perr != nil {
			errs = append(errs, perr)
		}
	}
	return errors.Join(errs...)
}

func notifyWatchersOfProblem(
	ctx context.Context, router *vessel.Router, channels *extpoints.Channels, chatStore *chatstore.Store,
	hints moduleapi.PRHintsFunc, target prlink.Target, watchers []productitems.PRWatch, ev moduleapi.PRAlert,
) error {
	if len(watchers) == 0 {
		return nil
	}
	var h moduleapi.PRHints
	if hints != nil {
		h = hints(moduleapi.PRRef{Provider: ev.Provider, Repo: ev.Repo, Number: ev.Number})
	}
	ownerEmail, ownerName := prlink.LookupOwnerContact(ctx, router, target.Vessel)
	var errs []error
	for _, w := range watchers {
		if ownerPaused(ctx, router, w.Vessel) {
			continue
		}
		participants := prlink.FormatWatcherParticipants(target, ownerEmail, ownerName, watchers, w)
		prompt := buildWatchedAlertPrompt(ev, h, participants, target.Vessel != "")
		if eerr := router.EnqueuePanePrompt(ctx, w.Vessel, w.SessionKey, prompt, autofixPromptSource); eerr != nil {
			slog.Warn("pr-alert: notify watcher failed",
				"vessel", w.Vessel, "session", w.SessionKey, "repo", ev.Repo, "number", ev.Number, "err", eerr)
			errs = append(errs, eerr)
			continue
		}
		if chatStore != nil {
			prlink.RecordEvent(ctx, chatStore, w.Vessel, w.SessionKey, buildWatchedPRProblemEventText(ev), "")
		}
		if perr := pingChatForPR(ctx, router, channels, chatStore, w.Vessel, w.SessionKey, buildWatchedPRProblemEventText(ev), buildWatchedPRProblemChatText(ev)); perr != nil {
			errs = append(errs, perr)
		}
	}
	return errors.Join(errs...)
}

func ownerPaused(ctx context.Context, router *vessel.Router, name string) bool {
	if router.Paused == nil {
		return false
	}
	var v poseidonv1alpha1.Vessel
	if err := router.K8s.Get(ctx, client.ObjectKey{Namespace: router.Namespace, Name: name}, &v); err != nil {
		return false
	}
	return router.PausedVessel(ctx, v.Name, v.Spec.OwnerID) != nil
}

type prAlertOutcome int

const (
	outcomeAutoFixing prAlertOutcome = iota
	outcomeManual
	outcomeCapReached
	outcomeHandoff
)

func (o prAlertOutcome) String() string {
	switch o {
	case outcomeAutoFixing:
		return "auto-fixing"
	case outcomeCapReached:
		return "cap-reached"
	case outcomeHandoff:
		return "handoff"
	default:
		return "manual"
	}
}

type prAlertNote struct {
	outcome prAlertOutcome
	attempt int
}

func decideAndDriveAutoFix(ctx context.Context, router *vessel.Router, target prlink.Target, ev moduleapi.PRAlert, hints moduleapi.PRHintsFunc, extraHeader string) (prAlertOutcome, int) {
	if ev.ClaimFix == nil {
		return outcomeManual, 0
	}
	attempt, claimed, err := ev.ClaimFix(ctx, maxAutoFixAttempts)
	if err != nil {
		slog.Warn("pr-alert: claim auto-fix failed, handing off", "repo", ev.Repo, "number", ev.Number, "err", err)
		return outcomeHandoff, 0
	}
	if !claimed {
		return outcomeCapReached, maxAutoFixAttempts
	}
	var h moduleapi.PRHints
	if hints != nil {
		h = hints(moduleapi.PRRef{Provider: ev.Provider, Repo: ev.Repo, Number: ev.Number})
	}
	if err := router.EnqueuePanePrompt(ctx, target.Vessel, target.SessionKey, buildAutoFixPrompt(ev, attempt, h, extraHeader), autofixPromptSource); err != nil {
		slog.Warn("pr-alert: auto-fix delivery failed, handing off",
			"vessel", target.Vessel, "session", target.SessionKey,
			"repo", ev.Repo, "number", ev.Number, "err", err)
		return outcomeHandoff, attempt
	}
	return outcomeAutoFixing, attempt
}

func holdWhileChatWorks(ctx context.Context, router *vessel.Router, target prlink.Target, ev moduleapi.PRAlert) bool {
	if ev.Hold == nil || ev.ClaimFix == nil {
		return false
	}
	var v poseidonv1alpha1.Vessel
	if err := router.K8s.Get(ctx, client.ObjectKey{Namespace: router.Namespace, Name: target.Vessel}, &v); err != nil {
		if client.IgnoreNotFound(err) != nil {
			slog.Warn("pr-alert: could not read the chat's turn state, delivering", "vessel", target.Vessel, "err", err)
		}
		return false
	}
	if !chatWorking(&v, target.SessionKey) {
		return false
	}
	slog.Debug("pr-alert: holding until the chat is idle",
		"vessel", target.Vessel, "session", target.SessionKey, "repo", ev.Repo, "number", ev.Number, "kind", ev.Kind)
	return true
}

func chatWorking(v *poseidonv1alpha1.Vessel, pane string) bool {
	chat, ok := v.ChatOfSession(pane)
	return ok && v.ChatTurnInFlight(chat)
}

// pingChatForPR posts text to the channel chat of the pane, or records event in one detached from its channel.
func pingChatForPR(ctx context.Context, router *vessel.Router, channels *extpoints.Channels, threads *chatstore.Store,
	vesselName, sessionKey, event, text string,
) error {
	var v poseidonv1alpha1.Vessel
	if err := router.K8s.Get(ctx, client.ObjectKey{Namespace: router.Namespace, Name: vesselName}, &v); err != nil {
		slog.Warn("pr-alert: could not load vessel for chat ping", "vessel", vesselName, "err", err)
		return nil
	}
	chat, ok := sessionChannelChat(ctx, StoredChatIDs(threads), &v, sessionKey)
	if !ok {
		return nil
	}
	if channels.Detached(ctx, chat) {
		prlink.RecordChatEvent(ctx, threads, chat.Source, chat.ExternalKey, event, "")
		return nil
	}
	if err := channels.Notify(ctx, chat, text); !errors.Is(err, moduleapi.ErrNoChannel) {
		return err
	}
	return nil
}

func buildPRPassedEventText(ev moduleapi.PRAlert) string {
	return "✅ CI passed on " + prlink.MarkdownRef(ev.Repo, ev.Number, ev.URL, "") + "."
}

func buildPRPassedChatText(ev moduleapi.PRAlert) string {
	text := "✅ CI passed on " + prProblemLabel(ev)
	if t := strings.TrimSpace(ev.Title); t != "" {
		text += fmt.Sprintf(" (%q)", t)
	}
	text += "."
	if u := strings.TrimSpace(ev.URL); u != "" {
		text += "\n" + u
	}
	return text
}

func buildPRProblemEventText(ev moduleapi.PRAlert, note prAlertNote) string {
	ref := prlink.MarkdownRef(ev.Repo, ev.Number, ev.URL, "")
	return fmt.Sprintf("%s on %s — %s", prProblemHeadline(ev), ref, prProblemActionLine(ev, note))
}

func buildPRProblemChatText(ev moduleapi.PRAlert, note prAlertNote) string {
	var b strings.Builder
	fmt.Fprintf(&b, "%s on %s", prProblemHeadline(ev), prProblemLabel(ev))
	if strings.TrimSpace(ev.Title) != "" {
		fmt.Fprintf(&b, " (%q)", strings.TrimSpace(ev.Title))
	}
	b.WriteString(".\n")
	if u := strings.TrimSpace(ev.URL); u != "" {
		fmt.Fprintf(&b, "%s\n", u)
	}
	b.WriteString(capitalizeFirst(prProblemActionLine(ev, note)))
	return b.String()
}

func prProblemActionLine(ev moduleapi.PRAlert, note prAlertNote) string {
	switch note.outcome {
	case outcomeAutoFixing:
		return fmt.Sprintf("on it, %s (attempt %d/%d).", prProblemFixVerb(ev), note.attempt, maxAutoFixAttempts)
	case outcomeCapReached:
		return fmt.Sprintf("I've tried to fix this %d times without it sticking — over to you. Reply `@poseidon fix it` to have me try again.", maxAutoFixAttempts)
	case outcomeHandoff:
		return "I couldn't wake the vessel to fix it automatically. Reply `@poseidon fix it` to retry, or take a look."
	default:
		return fmt.Sprintf("reply `@poseidon fix it` and I'll %s.", prProblemFixVerb(ev))
	}
}

func prProblemHeadline(ev moduleapi.PRAlert) string {
	switch ev.Kind {
	case moduleapi.PRAlertConflicts:
		return "⚠️ Merge conflicts"
	default:
		return "⚠️ CI is failing"
	}
}

func prProblemFixVerb(ev moduleapi.PRAlert) string {
	switch ev.Kind {
	case moduleapi.PRAlertConflicts:
		return "rebasing onto the base branch and resolving the conflicts"
	default:
		return "pulling the failing checks and pushing a fix"
	}
}

func prProblemLabel(ev moduleapi.PRAlert) string {
	return fmt.Sprintf("%s#%d", ev.Repo, ev.Number)
}

func buildAutoFixPrompt(ev moduleapi.PRAlert, attempt int, h moduleapi.PRHints, extraHeader string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Automated PR health check (attempt %d of %d): ", attempt, maxAutoFixAttempts)
	pr := fmt.Sprintf("%s PR#%d", ev.Repo, ev.Number)
	switch ev.Kind {
	case moduleapi.PRAlertConflicts:
		fmt.Fprintf(&b, "%s now conflicts with its base branch.\n\n", pr)
		if extraHeader != "" {
			b.WriteString(extraHeader + "\n")
		}
		b.WriteString(
			"Rebase it onto the latest base and resolve the conflicts: " +
				"`git fetch origin \"+refs/heads/<base>:refs/remotes/origin/<base>\"`, " +
				"`git rebase origin/<base>` (<base> is the PR's base branch, usually main; " +
				"a plain `git fetch origin` in a single-branch clone leaves origin/<base> missing or stale), " +
				"fix each conflict, " +
				"then force-push with lease (`git push --force-with-lease`). " +
				"Confirm the pull request is mergeable afterward.")
		if checks := strings.TrimSpace(h.Checks); checks != "" {
			b.WriteString(" " + checks)
		}
	default:
		fmt.Fprintf(&b, "CI is failing on %s.\n\n", pr)
		if extraHeader != "" {
			b.WriteString(extraHeader + "\n")
		}
		checks := strings.TrimSpace(h.Checks)
		if checks == "" {
			checks = "Inspect the failing CI checks and read their failure logs."
		}
		reply := strings.TrimSpace(h.Reply)
		if reply == "" {
			reply = "say so on the PR"
		}
		next := "Then end your turn: you are woken if a check fails again."
		if attempt >= maxAutoFixAttempts {
			next = "Then watch the checks until they settle: nothing wakes you after this attempt."
		}
		fmt.Fprintf(&b,
			"%s Fix the cause and push. %s "+
				"If the failure is genuinely not your change's fault (flaky or infra), "+
				"%s rather than forcing a merge.",
			checks, next, reply)
	}
	if strings.TrimSpace(ev.URL) != "" {
		fmt.Fprintf(&b, "\n\nPR: %s", strings.TrimSpace(ev.URL))
	}
	return b.String()
}

func buildWatchedAlertPrompt(ev moduleapi.PRAlert, h moduleapi.PRHints, participants string, hasOwner bool) string {
	var b strings.Builder
	pr := fmt.Sprintf("%s PR#%d", ev.Repo, ev.Number)
	switch ev.Kind {
	case moduleapi.PRAlertConflicts:
		fmt.Fprintf(&b, "%s %s now conflicts with its base branch.\n\n", watchedAlertPromptOpening, pr)
	default:
		fmt.Fprintf(&b, "%s CI is failing on %s.\n\n", watchedAlertPromptOpening, pr)
	}
	b.WriteString(participants)
	if strings.TrimSpace(ev.URL) != "" {
		fmt.Fprintf(&b, "PR: %s\n", strings.TrimSpace(ev.URL))
	}
	b.WriteString("\n")
	if checks := strings.TrimSpace(h.Checks); checks != "" && ev.Kind != moduleapi.PRAlertConflicts {
		b.WriteString(checks + " ")
	}
	if hasOwner {
		b.WriteString("You are watching this PR rather than owning it; the PR owner session is also notified and handles auto-fix. Check whether this affects your work or coordinate before pushing fixes.")
	} else {
		b.WriteString("You are watching this PR (opened outside Poseidon). Check whether this affects your work or needs a fix from you, and coordinate with any other watchers.")
	}
	return b.String()
}

func buildWatchedPRProblemEventText(ev moduleapi.PRAlert) string {
	ref := prlink.MarkdownRef(ev.Repo, ev.Number, ev.URL, "")
	return fmt.Sprintf("%s on %s (watched PR).", prProblemHeadline(ev), ref)
}

func buildWatchedPRProblemChatText(ev moduleapi.PRAlert) string {
	var b strings.Builder
	fmt.Fprintf(&b, "%s on %s", prProblemHeadline(ev), prProblemLabel(ev))
	if strings.TrimSpace(ev.Title) != "" {
		fmt.Fprintf(&b, " (%q)", strings.TrimSpace(ev.Title))
	}
	b.WriteString(" (watched PR).")
	if u := strings.TrimSpace(ev.URL); u != "" {
		fmt.Fprintf(&b, "\n%s", u)
	}
	return b.String()
}

func capitalizeFirst(s string) string {
	if s == "" {
		return s
	}
	r := []rune(s)
	r[0] = []rune(strings.ToUpper(string(r[0])))[0]
	return string(r)
}

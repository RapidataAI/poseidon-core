package prlink

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"

	"github.com/RapidataAI/poseidon-core/gateway/internal/chatstore"
	"github.com/RapidataAI/poseidon-core/gateway/internal/vessel"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
)

// Deliverer wakes a vessel and injects a prompt into one of its sessions ("" is the default one).
type Deliverer interface {
	DeliverToVessel(ctx context.Context, vesselName, sessionKey, prompt string) error
}

// Openings of the prompts injected on PR events; isRelayPromptEcho drops transcript turns starting with one.
const (
	ReviewPostedOpening   = "A new review was just posted on one of your PRs."
	ReadyForReviewOpening = "One of your PRs was just marked ready for review (it left draft state)."
	CommentPostedOpening  = "A new comment was just posted on one of your PRs."
	MergedOpening         = "One of your PRs was just merged."
)

const eventExcerptLen = 140

// RecordEvent adds text as a compact VCS-origin row in the chat that opened the PR.
func RecordEvent(ctx context.Context, store *chatstore.Store, vesselName, sessionKey, text, actor string) {
	RecordChatEvent(ctx, store, chatstore.SourceDashboard, cmp.Or(strings.TrimSpace(sessionKey), vesselName), text, actor)
}

// RecordChatEvent is RecordEvent for the chat of any source.
func RecordChatEvent(ctx context.Context, store *chatstore.Store, source, externalKey, text, actor string) {
	if _, err := store.AppendBySourceKey(ctx, source, externalKey, chatstore.AppendInput{
		Role: chatstore.RoleUser, Text: text, Origin: chatstore.OriginVCS, Sender: actor,
	}); err != nil {
		slog.WarnContext(ctx, "vcs-event: record failed", "source", source, "key", externalKey, "err", err)
	}
}

// MarkdownRef renders "repo#N" linked to url, else prURL, else unlinked.
func MarkdownRef(repo string, number int, url, prURL string) string {
	label := fmt.Sprintf("%s#%d", repo, number)
	link := strings.TrimSpace(url)
	if link == "" {
		link = strings.TrimSpace(prURL)
	}
	if link == "" {
		return label
	}
	return fmt.Sprintf("[%s](%s)", label, link)
}

func eventExcerpt(body string) string {
	t := strings.Join(strings.Fields(body), " ")
	if t == "" {
		return ""
	}
	if r := []rune(t); len(r) > eventExcerptLen {
		t = strings.TrimSpace(string(r[:eventExcerptLen])) + "…"
	}
	return "\n> " + t
}

const answeredElsewhere = " — responders are answering its threads"

func buildReviewEventText(ev moduleapi.ReviewEvent) string {
	ref := MarkdownRef(ev.Repo, ev.Number, ev.URL, ev.PRURL)
	var action string
	switch strings.ToLower(ev.State) {
	case "approved":
		action = "approved " + ref
	case "changes_requested":
		action = "requested changes on " + ref
	case "dismissed":
		action = "dismissed a review on " + ref
	default:
		action = "reviewed " + ref
	}
	return fmt.Sprintf("@%s %s%s", ev.Reviewer, action, eventExcerpt(ev.Body))
}

func buildCommentEventText(ev moduleapi.CommentEvent) string {
	ref := MarkdownRef(ev.Repo, ev.Number, ev.URL, ev.PRURL)
	where := ""
	if ev.Inline && strings.TrimSpace(ev.Path) != "" {
		where = fmt.Sprintf(" (`%s`)", ev.Path)
	}
	return fmt.Sprintf("@%s commented on %s%s%s", ev.Commenter, ref, where, eventExcerpt(ev.Body))
}

func buildReadyForReviewEventText(ev moduleapi.ReadyForReviewEvent) string {
	return MarkdownRef(ev.Repo, ev.Number, "", ev.PRURL) + " was marked ready for review"
}

func resolveHints(fn moduleapi.PRHintsFunc, provider, repo string, number int) moduleapi.PRHints {
	if fn == nil {
		return moduleapi.PRHints{}
	}
	return fn(moduleapi.PRRef{Provider: provider, Repo: repo, Number: number})
}

// DeliverReview wakes the vessel that opened a PR and any watching sessions on a posted review.
func DeliverReview(router *vessel.Router, deliverer Deliverer, store *chatstore.Store, hints moduleapi.PRHintsFunc) func(context.Context, moduleapi.ReviewEvent) error {
	return func(ctx context.Context, ev moduleapi.ReviewEvent) error {
		cands, err := Candidates(ctx, router, ev.Repo)
		if err != nil {
			return err
		}
		target := MatchTarget(cands, ev.Provider, ev.Repo, ev.Number)
		watchers, err := Watchers(ctx, router, ev.Provider, ev.Repo, ev.Number, target)
		if err != nil {
			return err
		}
		if target.Vessel == "" && len(watchers) == 0 {
			slog.InfoContext(ctx, "review-webhook: no linked vessel for PR",
				"provider", ev.Provider, "repo", ev.Repo, "number", ev.Number, "state", ev.State)
			return nil
		}
		h := resolveHints(hints, ev.Provider, ev.Repo, ev.Number)
		var errs []error
		if target.Vessel != "" {
			if ev.Claimed {
				RecordEvent(ctx, store, target.Vessel, target.SessionKey, buildReviewEventText(ev)+answeredElsewhere, ev.Reviewer)
			} else {
				slog.InfoContext(ctx, "review-webhook: delivering review to vessel",
					"vessel", target.Vessel, "session", target.SessionKey,
					"provider", ev.Provider, "repo", ev.Repo, "number", ev.Number, "state", ev.State)
				if err := deliverer.DeliverToVessel(ctx, target.Vessel, target.SessionKey,
					buildReviewPostedPrompt(ev, h, FormatOwnerWatchers(watchers))); err != nil {
					errs = append(errs, err)
				} else {
					RecordEvent(ctx, store, target.Vessel, target.SessionKey, buildReviewEventText(ev), ev.Reviewer)
				}
			}
		}
		if len(watchers) > 0 {
			ownerEmail, ownerName := LookupOwnerContact(ctx, router, target.Vessel)
			for _, w := range watchers {
				slog.InfoContext(ctx, "review-webhook: delivering review to watcher",
					"vessel", w.Vessel, "session", w.SessionKey,
					"provider", ev.Provider, "repo", ev.Repo, "number", ev.Number, "state", ev.State)
				participants := FormatWatcherParticipants(target, ownerEmail, ownerName, watchers, w)
				if err := deliverer.DeliverToVessel(ctx, w.Vessel, w.SessionKey,
					buildWatchedReviewPostedPrompt(ev, h, participants)); err != nil {
					errs = append(errs, err)
					continue
				}
				RecordEvent(ctx, store, w.Vessel, w.SessionKey, buildReviewEventText(ev), ev.Reviewer)
			}
		}
		return errors.Join(errs...)
	}
}

func buildReviewPostedPrompt(ev moduleapi.ReviewEvent, h moduleapi.PRHints, extraHeader string) string {
	var b strings.Builder
	b.WriteString(ReviewPostedOpening + "\n\n")
	writeReviewHeader(&b, ev, extraHeader)
	b.WriteString(readThreadsGuidance(h))
	b.WriteString(" ")
	switch {
	case strings.EqualFold(ev.State, "approved"):
		b.WriteString("This review **approves** the PR. If it left inline comments to address, handle those and push. " +
			"Don't merge it yourself: a person merges it or signs it off, and you keep CI green until then.")
	case strings.EqualFold(ev.State, "changes_requested"):
		fmt.Fprintf(&b,
			"This review **requests changes**. Make them and push; "+
				"if you disagree or it's already addressed, %s ",
			replyGuidance(h))
		b.WriteString(requestReviewGuidance(h, ev.Reviewer))
	default:
		fmt.Fprintf(&b,
			"Then act on it: if changes are requested, make them and push; "+
				"if you disagree or it's already addressed, %s "+
				"If it needs no action, you can leave it.",
			replyGuidance(h))
	}
	return b.String()
}

func buildWatchedReviewPostedPrompt(ev moduleapi.ReviewEvent, h moduleapi.PRHints, participants string) string {
	var b strings.Builder
	b.WriteString(WatchedReviewPostedOpening + "\n\n")
	writeReviewHeader(&b, ev, participants)
	b.WriteString(readThreadsGuidance(h))
	b.WriteString(" ")
	if ev.Claimed {
		b.WriteString("The PR owner's responder is answering the inline threads. ")
	}
	b.WriteString("You are watching this PR rather than owning it — check whether this review affects your work or needs your input, and coordinate with the owner or other watchers instead of duplicating changes.")
	return b.String()
}

func writeReviewHeader(b *strings.Builder, ev moduleapi.ReviewEvent, extraHeader string) {
	fmt.Fprintf(b, "PR: %s PR#%d", ev.Repo, ev.Number)
	if strings.TrimSpace(ev.PRTitle) != "" {
		fmt.Fprintf(b, " (%q)", ev.PRTitle)
	}
	b.WriteString("\n")
	b.WriteString(extraHeader)
	if ev.Reviewer != "" {
		fmt.Fprintf(b, "Reviewer: @%s\n", ev.Reviewer)
	}
	fmt.Fprintf(b, "Verdict: %s\n", humanReviewState(ev.State))
	if ev.URL != "" {
		fmt.Fprintf(b, "Review: %s\n", ev.URL)
	}
	b.WriteString("\n")
	if strings.TrimSpace(ev.Body) != "" {
		fmt.Fprintf(b, "Review summary:\n%s\n\n", strings.TrimSpace(ev.Body))
	} else {
		b.WriteString("(The review left no summary text — any substance is in inline comments.)\n\n")
	}
}

// RecordReadyForReview notes in the opening chat and any watching chats that a PR left draft.
func RecordReadyForReview(router *vessel.Router, store *chatstore.Store) func(context.Context, moduleapi.ReadyForReviewEvent) error {
	return func(ctx context.Context, ev moduleapi.ReadyForReviewEvent) error {
		cands, err := Candidates(ctx, router, ev.Repo)
		if err != nil {
			return err
		}
		target := MatchTarget(cands, ev.Provider, ev.Repo, ev.Number)
		watchers, err := Watchers(ctx, router, ev.Provider, ev.Repo, ev.Number, target)
		if err != nil {
			return err
		}
		text := buildReadyForReviewEventText(ev)
		if target.Vessel != "" {
			RecordEvent(ctx, store, target.Vessel, target.SessionKey, text, "")
		}
		for _, w := range watchers {
			RecordEvent(ctx, store, w.Vessel, w.SessionKey, text, "")
		}
		return nil
	}
}

// DeliverComment wakes the owning vessel and any watching sessions on a posted PR comment.
func DeliverComment(router *vessel.Router, deliverer Deliverer, store *chatstore.Store, hints moduleapi.PRHintsFunc) func(context.Context, moduleapi.CommentEvent) (bool, error) {
	return func(ctx context.Context, ev moduleapi.CommentEvent) (bool, error) {
		cands, err := Candidates(ctx, router, ev.Repo)
		if err != nil {
			return false, err
		}
		target := MatchTarget(cands, ev.Provider, ev.Repo, ev.Number)
		watchers, err := Watchers(ctx, router, ev.Provider, ev.Repo, ev.Number, target)
		if err != nil {
			return false, err
		}
		if target.Vessel == "" && len(watchers) == 0 {
			slog.InfoContext(ctx, "comment-webhook: no linked vessel for PR",
				"provider", ev.Provider, "repo", ev.Repo, "number", ev.Number, "commenter", ev.Commenter)
			return false, nil
		}
		h := resolveHints(hints, ev.Provider, ev.Repo, ev.Number)
		delivered := false
		var errs []error
		if target.Vessel != "" {
			if ev.Claimed {
				RecordEvent(ctx, store, target.Vessel, target.SessionKey, buildCommentEventText(ev)+answeredElsewhere, ev.Commenter)
				delivered = true
			} else {
				slog.InfoContext(ctx, "comment-webhook: delivering comment to vessel",
					"vessel", target.Vessel, "session", target.SessionKey,
					"provider", ev.Provider, "repo", ev.Repo, "number", ev.Number, "commenter", ev.Commenter)
				if err := deliverer.DeliverToVessel(ctx, target.Vessel, target.SessionKey,
					buildCommentPostedPrompt(ev, h, FormatOwnerWatchers(watchers))); err != nil {
					errs = append(errs, err)
				} else {
					RecordEvent(ctx, store, target.Vessel, target.SessionKey, buildCommentEventText(ev), ev.Commenter)
					delivered = true
				}
			}
		}
		if len(watchers) > 0 {
			ownerEmail, ownerName := LookupOwnerContact(ctx, router, target.Vessel)
			for _, w := range watchers {
				slog.InfoContext(ctx, "comment-webhook: delivering comment to watcher",
					"vessel", w.Vessel, "session", w.SessionKey,
					"provider", ev.Provider, "repo", ev.Repo, "number", ev.Number, "commenter", ev.Commenter)
				participants := FormatWatcherParticipants(target, ownerEmail, ownerName, watchers, w)
				if err := deliverer.DeliverToVessel(ctx, w.Vessel, w.SessionKey,
					buildWatchedCommentPostedPrompt(ev, h, participants)); err != nil {
					errs = append(errs, err)
					continue
				}
				RecordEvent(ctx, store, w.Vessel, w.SessionKey, buildCommentEventText(ev), ev.Commenter)
				delivered = true
			}
		}
		return delivered, errors.Join(errs...)
	}
}

func buildCommentPostedPrompt(ev moduleapi.CommentEvent, h moduleapi.PRHints, extraHeader string) string {
	var b strings.Builder
	b.WriteString(CommentPostedOpening + "\n\n")
	writeCommentHeader(&b, ev, extraHeader)
	fmt.Fprintf(&b,
		"This is a single comment, not a formal review. First read the surrounding discussion (%s) "+
			"and decide whether it actually needs you. Many comments won't: chatter between others, an "+
			"acknowledgement, or a point already answered earlier in the thread. In those cases do nothing "+
			"— do not post to acknowledge and do not restate an answer that's already there. Only when it "+
			"asks you for a change or a question genuinely aimed at you: make the change and push, or %s "+
			"When in doubt, stay silent rather than add noise.",
		readThreadsGuidance(h), replyGuidance(h))
	return b.String()
}

func buildWatchedCommentPostedPrompt(ev moduleapi.CommentEvent, h moduleapi.PRHints, participants string) string {
	var b strings.Builder
	b.WriteString(WatchedCommentPostedOpening + "\n\n")
	writeCommentHeader(&b, ev, participants)
	fmt.Fprintf(&b,
		"Read the surrounding discussion (%s) and decide whether it needs you. You are watching this PR rather than owning it — stay silent unless it directly affects your work or asks for your input.",
		readThreadsGuidance(h))
	return b.String()
}

func writeCommentHeader(b *strings.Builder, ev moduleapi.CommentEvent, extraHeader string) {
	fmt.Fprintf(b, "PR: %s PR#%d", ev.Repo, ev.Number)
	if strings.TrimSpace(ev.PRTitle) != "" {
		fmt.Fprintf(b, " (%q)", ev.PRTitle)
	}
	b.WriteString("\n")
	b.WriteString(extraHeader)
	if ev.Commenter != "" {
		fmt.Fprintf(b, "Commenter: @%s\n", ev.Commenter)
	}
	switch {
	case ev.Inline && strings.TrimSpace(ev.Path) != "":
		fmt.Fprintf(b, "Location: inline comment on %s\n", ev.Path)
	case ev.Inline:
		b.WriteString("Location: inline comment on the diff\n")
	default:
		b.WriteString("Location: PR conversation\n")
	}
	if ev.URL != "" {
		fmt.Fprintf(b, "Comment: %s\n", ev.URL)
	}
	b.WriteString("\n")
	if strings.TrimSpace(ev.Body) != "" {
		fmt.Fprintf(b, "Comment:\n%s\n\n", strings.TrimSpace(ev.Body))
	}
}

func readThreadsGuidance(h moduleapi.PRHints) string {
	if s := strings.TrimSpace(h.ReadThreads); s != "" {
		return s
	}
	return "Read the full review and inline comment threads on the pull request."
}

func replyGuidance(h moduleapi.PRHints) string {
	if s := strings.TrimSpace(h.Reply); s != "" {
		return s
	}
	return "reply on the pull request explaining your reasoning."
}

func requestReviewGuidance(h moduleapi.PRHints, reviewer string) string {
	who := "the reviewer"
	if strings.TrimSpace(reviewer) != "" {
		who = "@" + strings.TrimSpace(reviewer)
	}
	if s := strings.TrimSpace(h.RequestReview); s != "" {
		return fmt.Sprintf("Once you've addressed the feedback (pushed your changes, or replied explaining why), "+
			"re-request the review from %s: %s", who, s)
	}
	return fmt.Sprintf("Once you've addressed the feedback (pushed your changes, or replied explaining why), "+
		"re-request the review from %s on the pull request.", who)
}

func humanReviewState(state string) string {
	switch strings.ToLower(state) {
	case "approved":
		return "Approved"
	case "changes_requested":
		return "Changes requested"
	case "commented":
		return "Commented"
	case "dismissed":
		return "Dismissed"
	default:
		return state
	}
}

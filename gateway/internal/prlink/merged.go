package prlink

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"

	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"
	"github.com/RapidataAI/poseidon-core/gateway/internal/chatstore"
	"github.com/RapidataAI/poseidon-core/gateway/internal/extpoints"
	"github.com/RapidataAI/poseidon-core/gateway/internal/productitems"
	"github.com/RapidataAI/poseidon-core/gateway/internal/vessel"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
)

// Merged is one PR crossing into merged (or closing with watchers), as LinkPR saw it.
type Merged struct {
	VesselName string // non-empty when the owning session should be notified of a merge
	SessionKey string // the chat that opened the PR; "" is the vessel's default chat
	Owner      Target // the PR's owner for watcher participant context, even when VesselName is empty
	PR         productitems.PR
	// FeatureDone is true when this merge moved the vessel's work-state to done.
	FeatureDone bool
	// Settled is true when this merge left the chat that opened the PR none open.
	Settled  bool
	Watchers []productitems.PRWatch
	Closed   bool // true when closed without merging (watcher notifications only)
}

// MergedNotifier runs once per PR, on its edge into merged (or terminal close with watchers).
type MergedNotifier func(ctx context.Context, ev Merged)

// SettledLines are the lines modules add to a settled chat's merged prompt; *extpoints.Chats is one.
type SettledLines interface {
	SettledLines(ctx context.Context, to moduleapi.ChatRef) []string
}

// ChatKey resolves the chats row (source, external key) a vessel's session writes into;
// ok is false for a vessel with no chat. agentapi.ChatSourceKey is it.
type ChatKey func(v *poseidonv1alpha1.Vessel, sessionKey string) (source, externalKey string, ok bool)

// NotifyMerged tells the owning session and any watching sessions that a PR merged (or closed for watchers).
func NotifyMerged(router *vessel.Router, deliverer Deliverer, channels *extpoints.Channels, store *chatstore.Store, chatKey ChatKey,
	lines SettledLines) MergedNotifier {
	return func(ctx context.Context, ev Merged) {
		if ev.VesselName != "" {
			notifyOwnerMerged(ctx, router, deliverer, channels, store, chatKey, lines, ev)
		}
		if len(ev.Watchers) > 0 {
			notifyWatchersTerminal(ctx, router, deliverer, channels, store, chatKey, ev)
		}
	}
}

func notifyOwnerMerged(ctx context.Context, router *vessel.Router, deliverer Deliverer, channels *extpoints.Channels, store *chatstore.Store, chatKey ChatKey,
	lines SettledLines, ev Merged) {
	v, err := router.VesselByName(ctx, ev.VesselName)
	if err != nil || v == nil {
		slog.WarnContext(ctx, "pr-merged: could not load vessel", "vessel", ev.VesselName, "err", err)
		return
	}
	lin, _ := router.Items.Lineages(ctx, []string{ev.VesselName})
	var extra []string
	if ev.Settled && lines != nil {
		extra = lines.SettledLines(ctx, moduleapi.ChatRef{Vessel: ev.VesselName, SessionKey: ev.SessionKey})
	}
	deliverMergedPrompt(ctx, deliverer, lin[ev.VesselName].Parent != "", ev, extra)
	source, externalKey, ok := chatKey(v, ev.SessionKey)
	if !ok {
		return // CLI or GitHub origin: no chat to tell; the board column is the surface
	}
	slog.InfoContext(ctx, "pr-merged: notifying chat",
		"vessel", ev.VesselName, "session", ev.SessionKey,
		"repo", ev.PR.Repo, "number", ev.PR.Number, "featureDone", ev.FeatureDone)
	tellChat(ctx, channels, store, source, externalKey, moduleapi.ChatRef{Vessel: ev.VesselName, SessionKey: ev.SessionKey},
		buildMergedEventText(ev), buildMergedChatText(ev))
}

// tellChat records event in a dashboard chat, or one detached from its channel, and marks it unread;
// any other chat gets text through its channel.
func tellChat(ctx context.Context, channels *extpoints.Channels, store *chatstore.Store, source, externalKey string,
	ref moduleapi.ChatRef, event, text string) {
	chat := moduleapi.ChannelChat{Source: source, ExternalKey: externalKey, Ref: ref}
	if source != chatstore.SourceDashboard {
		id, err := store.ChatIDBySourceKey(ctx, source, externalKey)
		if err != nil {
			slog.WarnContext(ctx, "pr-terminal: chat id lookup failed", "vessel", ref.Vessel, "source", source, "err", err)
		}
		chat.ID = id
	}
	if source == chatstore.SourceDashboard || channels.Detached(ctx, chat) {
		RecordChatEvent(ctx, store, source, externalKey, event, "")
		if err := store.MarkAgentTurn(ctx, source, externalKey); err != nil {
			slog.WarnContext(ctx, "pr-terminal: mark chat unread failed", "vessel", ref.Vessel, "err", err)
		}
		return
	}
	if err := channels.Notify(ctx, chat, text); err != nil && !errors.Is(err, moduleapi.ErrNoChannel) {
		slog.WarnContext(ctx, "pr-terminal: channel notify failed", "vessel", ref.Vessel, "source", source, "err", err)
	}
}

func notifyWatchersTerminal(ctx context.Context, router *vessel.Router, deliverer Deliverer, channels *extpoints.Channels, store *chatstore.Store, chatKey ChatKey, ev Merged) {
	owner := ev.Owner
	if owner.Vessel == "" && ev.VesselName != "" {
		owner = Target{Vessel: ev.VesselName, SessionKey: ev.SessionKey}
	}
	ownerEmail, ownerName := LookupOwnerContact(ctx, router, owner.Vessel)
	for _, w := range ev.Watchers {
		v, err := router.VesselByName(ctx, w.Vessel)
		if err != nil || v == nil {
			slog.WarnContext(ctx, "pr-watch-terminal: could not load watcher vessel", "vessel", w.Vessel, "err", err)
			continue
		}
		if deliverer != nil {
			participants := FormatWatcherParticipants(owner, ownerEmail, ownerName, ev.Watchers, w)
			if err := deliverer.DeliverToVessel(ctx, w.Vessel, w.SessionKey, buildWatchedTerminalPrompt(ev, participants)); err != nil {
				slog.WarnContext(ctx, "pr-watch-terminal: deliver to watcher failed", "vessel", w.Vessel, "err", err)
			}
		}
		source, externalKey, ok := chatKey(v, w.SessionKey)
		if !ok {
			continue
		}
		tellChat(ctx, channels, store, source, externalKey, moduleapi.ChatRef{Vessel: w.Vessel, SessionKey: w.SessionKey},
			buildWatchedTerminalEventText(ev), buildWatchedTerminalChatText(ev))
	}
}

// deliverMergedPrompt skips a child whose merge completed its work: the report-up nudge
// on the done edge already wakes it with every PR's final state and the settled lines.
func deliverMergedPrompt(ctx context.Context, deliverer Deliverer, hasParent bool, ev Merged, extra []string) {
	if deliverer == nil || (ev.FeatureDone && hasParent) {
		return
	}
	prompt := buildMergedPrompt(ev)
	if len(extra) > 0 {
		prompt += "\n\n" + strings.Join(extra, "\n")
	}
	if err := deliverer.DeliverToVessel(ctx, ev.VesselName, ev.SessionKey, prompt); err != nil {
		slog.WarnContext(ctx, "pr-merged: deliver to agent failed", "vessel", ev.VesselName, "err", err)
	}
}

func buildMergedPrompt(ev Merged) string {
	var b strings.Builder
	b.WriteString(MergedOpening + "\n\n")
	fmt.Fprintf(&b, "PR: %s PR#%d\n", ev.PR.Repo, ev.PR.Number)
	b.WriteString(FormatOwnerWatchers(ev.Watchers))
	if u := strings.TrimSpace(ev.PR.URL); u != "" {
		fmt.Fprintf(&b, "Link: %s\n", u)
	}
	b.WriteString("\n")
	if ev.FeatureDone {
		b.WriteString("Every PR you opened for this task has now landed. ")
	} else {
		b.WriteString("Other PRs you opened for this task are still open. ")
	}
	b.WriteString("The merge itself needs nothing from you. If a next step was waiting on it — a stacked PR " +
		"to rebase, a follow-up you deferred until this landed — carry it on now. Otherwise acknowledge it " +
		"in one line and stop.")
	return b.String()
}

func buildWatchedTerminalPrompt(ev Merged, participants string) string {
	var b strings.Builder
	if ev.Closed {
		b.WriteString(WatchedClosedOpening + "\n\n")
	} else {
		b.WriteString(WatchedMergedOpening + "\n\n")
	}
	fmt.Fprintf(&b, "PR: %s PR#%d\n", ev.PR.Repo, ev.PR.Number)
	b.WriteString(participants)
	if u := strings.TrimSpace(ev.PR.URL); u != "" {
		fmt.Fprintf(&b, "Link: %s\n", u)
	}
	b.WriteString("\n")
	if ev.Closed {
		b.WriteString("Your watch on this PR has ended. If your work depended on it, decide how to proceed or let the user know.")
	} else {
		b.WriteString("Your watch on this PR has ended. If a next step was waiting on this PR — a stacked PR to rebase, a package bump, or a follow-up — carry it on now. Otherwise acknowledge it in one line and stop.")
	}
	return b.String()
}

func buildWatchedTerminalEventText(ev Merged) string {
	ref := MarkdownRef(ev.PR.Repo, ev.PR.Number, ev.PR.URL, "")
	if ev.Closed {
		return "🚫 " + ref + " was closed without merging"
	}
	return "🎉 " + ref + " was merged"
}

func buildWatchedTerminalChatText(ev Merged) string {
	var b strings.Builder
	if ev.Closed {
		fmt.Fprintf(&b, "🚫 %s#%d was closed without merging.", ev.PR.Repo, ev.PR.Number)
	} else {
		fmt.Fprintf(&b, "🎉 %s#%d was merged.", ev.PR.Repo, ev.PR.Number)
	}
	if u := strings.TrimSpace(ev.PR.URL); u != "" {
		fmt.Fprintf(&b, "\n%s", u)
	}
	return b.String()
}

func buildMergedEventText(ev Merged) string {
	text := "🎉 " + MarkdownRef(ev.PR.Repo, ev.PR.Number, ev.PR.URL, "") + " was merged"
	if ev.FeatureDone {
		text += " — every PR has landed"
	}
	return text
}

// buildMergedChatText puts the raw URL on its own line: not every chat channel renders markdown links.
func buildMergedChatText(ev Merged) string {
	var b strings.Builder
	fmt.Fprintf(&b, "🎉 %s#%d was merged.", ev.PR.Repo, ev.PR.Number)
	if u := strings.TrimSpace(ev.PR.URL); u != "" {
		fmt.Fprintf(&b, "\n%s", u)
	}
	if ev.FeatureDone {
		b.WriteString("\nEvery PR has landed.")
	}
	return b.String()
}

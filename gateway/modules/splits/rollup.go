package splits

import (
	"context"
	"fmt"
	"log/slog"
	"strings"

	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
)

// reportUpSource tags the completion nudge in the operator's delivery logs, alongside
// "chat"/"review"/"child"; it is also the nudge's relay name.
const reportUpSource = "report-up"

// reportUpOpening opens the nudge, and its relay recognises the echo by it.
const reportUpOpening = "Your work on this task just reached `done`."

func isReportUpEcho(text string) bool { return strings.HasPrefix(text, reportUpOpening) }

// rollUp keeps the tree's work states and its completion turns moving when a vessel's
// work-state changes: a vessel whose own work reached done is told to report it to its
// parent, and every change refolds the parent from its children.
type rollUp struct {
	store    *Store
	work     moduleapi.WorkPoint
	sessions moduleapi.SessionPoint
	chats    moduleapi.ChatPoint
}

func (u rollUp) changed(ctx context.Context, c moduleapi.WorkChange) {
	parents, err := u.store.Parents(ctx, []string{c.Vessel})
	if err != nil {
		slog.WarnContext(ctx, "splits: read the parent for a roll-up failed", "vessel", c.Vessel, "err", err)
		return
	}
	parent, ok := parents[c.Vessel]
	if !ok {
		return
	}
	if c.To == string(moduleapi.WorkDone) && !c.Derived {
		u.nudgeReportUp(ctx, c.Vessel, parent)
	}
	u.refold(ctx, parent)
}

// refold recomputes a conductor's work-state from its children's and writes it as a derived
// change, which refolds its own parent in turn. A conductor still waiting on a decision about
// its own split keeps its state.
func (u rollUp) refold(ctx context.Context, name string) {
	if pending, err := u.store.HasPending(ctx, name); err != nil || pending {
		return
	}
	states, err := u.store.ChildStates(ctx, name)
	if err != nil || len(states) == 0 {
		return
	}
	if err := u.work.SetState(ctx, name, foldWorkStates(states), true); err != nil {
		slog.WarnContext(ctx, "splits: rolling up a conductor's work-state failed", "vessel", name, "err", err)
	}
}

// nudgeReportUp wakes a node that just finished its *own* work so it reports that
// completion to its parent itself, in its own words. The parent is deliberately not
// woken from here: only the child knows which part of what it did the parent needs,
// so this turn just hands it the final state of its PRs and points it at the endpoint.
func (u rollUp) nudgeReportUp(ctx context.Context, name, parent string) {
	var prs []moduleapi.PR
	if cards, err := u.sessions.Cards(ctx, moduleapi.Viewer{}, []moduleapi.CardRef{{Vessel: name}},
		moduleapi.CardOptions{WorkRecord: true}); err != nil {
		slog.WarnContext(ctx, "report-up: read PRs failed", "vessel", name, "err", err)
	} else if len(cards) == 1 {
		prs = cards[0].PRs
	}
	to := moduleapi.ChatRef{Vessel: name}
	prompt := buildReportUpPrompt(parent, prs)
	if lines := u.chats.SettledLines(ctx, to); len(lines) > 0 {
		prompt += "\n\n" + strings.Join(lines, "\n")
	}
	if err := u.chats.Inject(ctx, to, reportUpSource, prompt,
		moduleapi.Unshown("a nudge to report up; the report the agent sends is what shows")); err != nil {
		slog.WarnContext(ctx, "report-up: nudge failed", "vessel", name, "parent", parent, "err", err)
		return
	}
	slog.InfoContext(ctx, "report-up: nudged node to report to parent", "vessel", name, "parent", parent)
}

// buildReportUpPrompt frames the turn injected into a node's own session when its
// work-state crosses into `done`. It tells the node what landed, that nothing has
// been said upward on its behalf, and what a report to the parent should contain.
func buildReportUpPrompt(parentName string, prs []moduleapi.PR) string {
	var b strings.Builder
	b.WriteString(reportUpOpening + "\n\n")
	if len(prs) > 0 {
		b.WriteString("Your tracked pull request(s):\n")
		for _, pr := range prs {
			state := pr.State
			if state == "" {
				state = "open"
			}
			fmt.Fprintf(&b, "  - %s #%d (%s)", pr.Repo, pr.Number, state)
			if strings.TrimSpace(pr.URL) != "" {
				fmt.Fprintf(&b, " %s", pr.URL)
			}
			b.WriteString("\n")
		}
	} else {
		b.WriteString("You reached done with no tracked pull request.\n")
	}
	fmt.Fprintf(&b, "\nNothing has been said to %s, the task that delegated this to you — Poseidon does not "+
		"announce your completion on your behalf, and your parent may still be waiting on this leg before it "+
		"can move. Report it yourself with POST /agent/message (target \"parent\").\n\n", parentName)
	b.WriteString("Keep it a report, not a re-run of your brief: what you delivered, the PR links and their " +
		"state, and anything that changes what your parent or a sibling still has to do — a contract you " +
		"altered, an assumption you had to make, a follow-up you deliberately left. If you already reported " +
		"this up, don't send it twice; you can stop here.\n")
	return b.String()
}

package splits

import (
	"context"
	"fmt"
	"log/slog"
	"strings"

	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
)

// decisionSource tags the acknowledgement in the operator's delivery logs, alongside
// "report-up"/"chat"/"review"; it is also the prompts' relay name.
const decisionSource = "decomposition"

// The openings of the decision prompts, which the relay recognises as their echo.
const (
	approvedOpening = "Your decomposition was approved."
	rejectedOpening = "Your decomposition was rejected"
)

// decisionShown leaves the decision prompts out of the chat: its proposal card already shows the decision.
var decisionShown = moduleapi.Unshown("the split's proposal card shows the decision")

// isDecisionEcho recognises an approval or rejection prompt in the transcript.
func isDecisionEcho(text string) bool {
	return strings.HasPrefix(text, approvedOpening) || strings.HasPrefix(text, rejectedOpening)
}

// spawnedChild pairs an approved subtask with the child vessel now running it,
// so the acknowledgement can name both.
type spawnedChild struct {
	name    string
	subtask ProposedSubtask
}

// notifyApproved tells a conductor its split was accepted and which vessel took
// which leg. Without this the node learns nothing until the first child reports
// its own completion up (/agent/message) — so it sits idle after the POST,
// unable to tell an approval from a still-pending one. Best-effort: a retired or
// deleted node only costs the acknowledgement, never the spawn.
func (d *Decider) notifyApproved(ctx context.Context, node string, children []spawnedChild) {
	if err := d.chats.Inject(ctx, moduleapi.ChatRef{Vessel: node}, decisionSource, buildApprovalPrompt(children),
		decisionShown); err != nil {
		slog.WarnContext(ctx, "decomposition: acknowledge approval to node failed", "vessel", node, "err", err)
		return
	}
	slog.InfoContext(ctx, "decomposition: acknowledged approval", "vessel", node, "children", len(children))
}

// notifyRejected tells a conductor its split was declined, so it re-plans or
// asks instead of waiting for children that will never arrive.
func (d *Decider) notifyRejected(ctx context.Context, node string) {
	if err := d.chats.Inject(ctx, moduleapi.ChatRef{Vessel: node}, decisionSource, buildRejectionPrompt(),
		decisionShown); err != nil {
		slog.WarnContext(ctx, "decomposition: acknowledge rejection to node failed", "vessel", node, "err", err)
		return
	}
	slog.InfoContext(ctx, "decomposition: acknowledged rejection", "vessel", node)
}

// buildApprovalPrompt frames the turn injected into a conductor's session once a
// human accepts its decomposition. It names each spawned node so the conductor
// can address them by vessel name, then sets the expectation that it coordinates
// rather than implements: the children own the code, and each one reports its own
// completion back up into this session.
//
// Detached nodes are listed separately and with the opposite instruction. They
// are the *only* thing here the node must not wait on: nothing about them rolls
// up, no report ever arrives, and /agent/message can't reach them — so a
// split that spawned nothing else has to leave the node free to carry on with its
// own work rather than parked waiting for a wake that will never come.
func buildApprovalPrompt(children []spawnedChild) string {
	kids, detached := splitByLineage(children)

	var b strings.Builder
	b.WriteString(approvedOpening)
	if len(kids) > 0 {
		fmt.Fprintf(&b, " %s now running:\n\n", pluralChildren(len(kids)))
		writeNodeList(&b, kids)
		b.WriteString("\nYou are the conductor now: each child owns its repo's code and PR, so do not " +
			"implement their work yourself. Each child messages you itself when it finishes, landing as a " +
			"`child` turn in this session, and your work state rolls up from theirs — there is nothing to " +
			"poll. If a requirement changes while they run, forward it to the affected child with POST " +
			"/agent/message instead of proposing a fresh split.\n")
	}
	if len(detached) > 0 {
		fmt.Fprintf(&b, "\n%s spawned as %s own feature, NOT as your %s:\n\n",
			pluralDetached(len(detached)), possessive(len(detached)), childWord(len(detached)))
		writeNodeList(&b, detached)
		b.WriteString("\nThose are not yours to track. They have no lineage back to you: no report " +
			"will arrive, nothing rolls up into your work state, and POST /agent/message cannot " +
			"reach them. Hand them off mentally and carry on — do not wait on them, and do not do their " +
			"work yourself.\n")
	}
	if len(kids) > 0 {
		b.WriteString("\nOtherwise you can stop here and wait.\n")
	}
	return b.String()
}

// splitByLineage partitions the spawned set into the nodes that report back and
// the detached ones that don't — the two halves the approval turn has to say
// opposite things about.
func splitByLineage(nodes []spawnedChild) (children, detached []spawnedChild) {
	for _, n := range nodes {
		if n.subtask.Detached {
			detached = append(detached, n)
		} else {
			children = append(children, n)
		}
	}
	return children, detached
}

// writeNodeList renders one "  - <vessel> [repo] — goal" line per node.
func writeNodeList(b *strings.Builder, nodes []spawnedChild) {
	for _, n := range nodes {
		fmt.Fprintf(b, "  - %s", n.name)
		if repo := strings.TrimSpace(n.subtask.Repo); repo != "" {
			fmt.Fprintf(b, " [%s]", repo)
		}
		if goal := strings.TrimSpace(n.subtask.Goal); goal != "" {
			fmt.Fprintf(b, " — %s", goal)
		}
		b.WriteString("\n")
	}
}

// buildRejectionPrompt frames the turn injected when a human declines a split.
// It steers the node away from re-POSTing the same proposal — the decision was a
// judgement about the shape of the work, so the next move is to talk to the human
// or do the work as a single leaf.
func buildRejectionPrompt() string {
	return rejectedOpening + " — no child sessions were created, and none will be.\n\n" +
		"Do not re-POST the same proposal. Either the split was the wrong shape or the work belongs " +
		"in a single PR after all. Ask the human what they'd prefer, or, if the work fits one repo, " +
		"do it yourself as a leaf.\n"
}

// pluralChildren renders the count as a sentence-leading subject.
func pluralChildren(n int) string {
	if n == 1 {
		return "1 child session is"
	}
	return fmt.Sprintf("%d child sessions are", n)
}

// pluralDetached, possessive and childWord agree the detached paragraph's grammar
// with its count, so a one-item split doesn't read "1 sessions ... their children".
func pluralDetached(n int) string {
	if n == 1 {
		return "1 session was"
	}
	return fmt.Sprintf("%d sessions were", n)
}

func possessive(n int) string {
	if n == 1 {
		return "its"
	}
	return "their"
}

func childWord(n int) string {
	if n == 1 {
		return "child"
	}
	return "children"
}

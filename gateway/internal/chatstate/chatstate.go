// Package chatstate decides which state a chat is in. The sidebar's section, a row's dot and
// line, and the chat header all draw this one answer, so they cannot disagree.
package chatstate

import (
	"fmt"
	"strings"
	"time"
)

// State is whose move a chat is: the reader's, its agent's, someone else's, or nobody's.
type State string

const (
	You     State = "you"
	Working State = "working"
	Waiting State = "waiting"
	Done    State = "done"
	Open    State = "open"
)

// A busy turn that never reported its end stops counting as one, as the server's sweep does.
const staleTurn = 30 * time.Minute

// Input is everything Derive reads about one chat, scoped to that chat's own session.
type Input struct {
	// Completed is the chat's own done flag: Mark as done, or a module closing it.
	Completed bool
	// Phase is the hosting vessel's, "" without one.
	Phase string
	// Activity is busy, idle or waiting; ActiveAt its heartbeat, else when the turn began.
	Activity string
	ActiveAt time.Time
	// Background is subagents or background work (a Workflow run) outliving the turn.
	Background bool
	// Asks is the open question, plan or split put to the reader, "" when none.
	Asks      string
	HeldWrite bool
	PRs       []PR
	// BlockCleared: the owner cleared this exact failure or dead end from the Inbox.
	BlockCleared bool
	// ChildAsks and ChildWorking roll a nested chat's ask (a held write included) and turn up to its parent.
	ChildAsks    string
	ChildWorking bool
}

// Result is a chat's state; Reason says why in one line, and Wait is set only for Waiting.
type Result struct {
	State  State
	Reason string
	Wait   *Wait
}

// Wait is who a Waiting chat waits on, and for what.
type Wait struct {
	Who  string
	What string
}

// PR is a pull request the chat opened; State is open, closed or merged.
type PR struct {
	Repo        string
	Number      int
	State       string
	Draft       bool
	ReviewByYou bool
	CanActSelf  bool
	// ChangesRequested: a review of the reader's own PR asks for changes nobody was asked to re-review.
	ChangesRequested bool
}

// Derive is the one place a chat's state is decided. An ask or a held write outranks everything,
// done included; a running turn outranks done; a failure does not.
func Derive(in Input, now time.Time) Result {
	switch {
	case in.Ask() != "":
		return Result{State: You, Reason: in.Ask()}
	case in.ChildAsks != "":
		return Result{State: You, Reason: "Fleet: " + in.ChildAsks}
	case working(in, now) || in.ChildWorking:
		return Result{State: Working}
	case in.Completed:
		return Result{State: Done}
	case in.Phase == "Failed" && !in.BlockCleared:
		return Result{State: You, Reason: "Vessel failed"}
	case deadEnd(in.PRs) && !in.BlockCleared:
		return Result{State: You, Reason: "Every PR closed unmerged"}
	}
	if r := readyPRs(in.PRs, func(pr PR) bool { return pr.ReviewByYou }); r != "" {
		return Result{State: You, Reason: "Review " + r}
	}
	if r := readyPRs(in.PRs, func(pr PR) bool { return pr.ChangesRequested }); r != "" {
		return Result{State: You, Reason: "Changes requested on " + r}
	}
	if w := openPRs(in.PRs); w != nil {
		return Result{State: Waiting, Wait: w}
	}
	return Result{State: Open}
}

// Ask is what the chat itself puts to the reader: its question, else a write held for approval.
func (in Input) Ask() string {
	if in.Asks == "" && in.HeldWrite {
		return "A write waits for your approval"
	}
	return in.Asks
}

// Working reports a turn running in the chat's own session right now.
func (in Input) Working(now time.Time) bool { return working(in, now) }

func working(in Input, now time.Time) bool {
	if in.Phase != "Running" || (in.Activity != "busy" && !in.Background) {
		return false
	}
	return in.ActiveAt.IsZero() || now.Sub(in.ActiveAt) <= staleTurn
}

// deadEnd mirrors the inbox's block rule: PRs exist and every one closed unmerged.
func deadEnd(prs []PR) bool {
	for _, pr := range prs {
		if pr.State != "closed" {
			return false
		}
	}
	return len(prs) > 0
}

// readyPRs names the open non-draft PRs that match, "" when none.
func readyPRs(prs []PR, match func(PR) bool) string {
	var names []string
	for _, pr := range prs {
		if !match(pr) || pr.Draft || (pr.State != "" && pr.State != "open") {
			continue
		}
		names = append(names, prLabel(pr))
	}
	return strings.Join(names, ", ")
}

// openPRs waits on whoever reviews and merges the chat's open PRs, nil when none is open. A PR no
// event confirmed yet has no state and counts as open; drafts and self-actionable PRs stay Open.
func openPRs(prs []PR) *Wait {
	var open []string
	for _, pr := range prs {
		if pr.Draft || pr.CanActSelf || (pr.State != "" && pr.State != "open") {
			continue
		}
		open = append(open, prLabel(pr))
	}
	if len(open) == 0 {
		return nil
	}
	return &Wait{Who: strings.Join(open, ", "), What: "review and merge"}
}

func prLabel(pr PR) string {
	_, name, _ := strings.Cut(pr.Repo, "/")
	if pr.Number > 0 {
		return fmt.Sprintf("%s#%d", name, pr.Number)
	}
	return name
}

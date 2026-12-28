package web

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/RapidataAI/poseidon-core/gateway/internal/attention"
	"github.com/RapidataAI/poseidon-core/gateway/internal/chatstate"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
)

// attachState sets each chat's State, StateReason and WaitingOn from chatstate.Derive. It runs
// after attachLive; a nested chat's ask, held write or running turn counts for every chat above it.
func (h *sessionsHandler) attachState(ctx context.Context, viewerID string, items []chatResponse, now time.Time) []chatstate.Input {
	var pending []string
	asks := map[string]func(string, json.RawMessage) string{}
	for _, ov := range h.ext.Overlays() {
		switch {
		case !ov.Overlay.Pending:
		case ov.Overlay.Asks != nil:
			for _, k := range ov.Overlay.Keys {
				asks[k] = ov.Overlay.Asks
			}
		default:
			pending = append(pending, ov.Overlay.Keys...)
		}
	}
	roles := h.viewerPRRoles(ctx, viewerID, items)
	ins := make([]chatstate.Input, len(items))
	index := make(map[string]int, len(items))
	for i := range items {
		ins[i] = stateInput(&items[i], pending, asks, roles)
		index[items[i].ID] = i
	}
	for i := range items {
		asks, busy := ins[i].Ask(), ins[i].Working(now)
		seen := map[string]bool{items[i].ID: true}
		for p := items[i].ParentChatID; p != "" && !seen[p]; {
			j, ok := index[p]
			if !ok {
				break
			}
			seen[p] = true
			if ins[j].ChildAsks == "" && asks != "" {
				ins[j].ChildAsks = asks
			}
			ins[j].ChildWorking = ins[j].ChildWorking || busy
			p = items[j].ParentChatID
		}
	}
	for i := range items {
		r := chatstate.Derive(ins[i], now)
		items[i].State, items[i].StateReason, items[i].WaitingOn = string(r.State), r.Reason, nil
		if r.Wait != nil {
			items[i].WaitingOn = &waitingOnResponse{Who: r.Wait.Who, What: r.Wait.What}
		}
	}
	return ins
}

// viewerPRRoles returns each open PR's role for viewerID, keyed with lower-cased repo names;
// it skips the lookup when no chat in items has an open non-draft PR.
func (h *sessionsHandler) viewerPRRoles(ctx context.Context, viewerID string, items []chatResponse) map[moduleapi.PRRef]moduleapi.PRViewerRole {
	if h.prViewerRoles == nil || viewerID == "" {
		return nil
	}
	refs := collectOpenPRRefs(items)
	if len(refs) == 0 {
		return nil
	}
	raw := h.prViewerRoles(ctx, viewerID, refs)
	if len(raw) == 0 {
		return nil
	}
	out := make(map[moduleapi.PRRef]moduleapi.PRViewerRole, len(raw))
	for ref, role := range raw {
		out[moduleapi.PRRef{Repo: strings.ToLower(ref.Repo), Number: ref.Number}] = role
	}
	return out
}

func collectOpenPRRefs(items []chatResponse) []moduleapi.PRRef {
	seen := map[moduleapi.PRRef]bool{}
	var refs []moduleapi.PRRef
	add := func(prs []prResponse) {
		for _, pr := range prs {
			if pr.Draft || pr.Repo == "" || pr.Number <= 0 || (pr.State != "" && pr.State != "open") {
				continue
			}
			key := moduleapi.PRRef{Repo: strings.ToLower(pr.Repo), Number: pr.Number}
			if !seen[key] {
				seen[key] = true
				refs = append(refs, moduleapi.PRRef{Repo: pr.Repo, Number: pr.Number})
			}
		}
	}
	for i := range items {
		if len(items[i].PRs) > 0 {
			add(items[i].PRs)
		} else if items[i].Live != nil && items[i].ID == items[i].Live.Chat {
			add(items[i].Live.PRs)
		}
	}
	return refs
}

// stateInput reads one chat's signals off its row and its live vessel, scoped to its own session:
// a sibling chat on the same pod never inherits this one's turn, question or PRs.
func stateInput(c *chatResponse, pendingKeys []string, asks map[string]func(string, json.RawMessage) string, roles map[moduleapi.PRRef]moduleapi.PRViewerRole) chatstate.Input {
	in := chatstate.Input{Completed: c.Completed}
	appendPR := func(pr prResponse) {
		role := roles[moduleapi.PRRef{Repo: strings.ToLower(pr.Repo), Number: pr.Number}]
		in.PRs = append(in.PRs, chatstate.PR{
			Repo:             pr.Repo,
			Number:           pr.Number,
			State:            pr.State,
			Draft:            pr.Draft,
			ReviewByYou:      role.ReviewRequested,
			CanActSelf:       role.CanActSelf,
			ChangesRequested: role.ChangesRequested,
		})
	}
	for _, pr := range c.PRs {
		appendPR(pr)
	}
	l := c.Live
	if l == nil {
		return in
	}
	in.Phase = l.Phase
	a := l.Chats[c.ID]
	activity, since, last, reason, kind := a.Activity, a.ActivitySince, a.LastActive, a.WaitingReason, a.WaitingKind
	inFlight := a.Subagents + a.BackgroundTasks
	// The vessel's PRs are its own chat's when that chat has none recorded itself.
	if c.ID == l.Chat && len(in.PRs) == 0 {
		for _, pr := range l.PRs {
			appendPR(pr)
		}
	}
	prs := make([]attention.PR, 0, len(in.PRs))
	for _, pr := range in.PRs {
		prs = append(prs, attention.PR{Repo: pr.Repo, Number: pr.Number, State: pr.State})
	}
	_, sig, blocked := attention.BlockState(l.Phase, prs)
	in.BlockCleared = blocked && sig == l.BlockDismissed
	in.Activity = activity
	in.Background = inFlight > 0
	if t := parseTime(cmp.Or(last, since)); t != nil {
		in.ActiveAt = *t
	}
	for _, q := range l.PendingQuestions {
		if q.ChatID == c.ID && len(q.Questions) > 0 {
			in.Asks = cmp.Or(q.Questions[0].Question, "A question for you")
			break
		}
	}
	if in.Asks == "" && l.Phase == "Running" && activity == "waiting" {
		switch {
		case kind == "plan":
			in.Asks = "Review the plan it wrote"
		case strings.TrimSpace(reason) != "":
			in.Asks = strings.Join(strings.Fields(markdownMarks.Replace(reason)), " ")
		default:
			in.Asks = "It is waiting on your reply"
		}
	}
	for _, k := range slices.Sorted(maps.Keys(asks)) {
		if v := l.extra[k]; in.Asks == "" && held(v) {
			in.Asks = askText(asks[k], k, v)
		}
	}
	for _, k := range pendingKeys {
		if held(l.extra[k]) {
			in.HeldWrite = true
		}
	}
	return in
}

// held reports an overlay value that lists something: not absent, null or empty.
func held(v json.RawMessage) bool {
	v = bytes.TrimSpace(v)
	return len(v) > 0 && !bytes.Equal(v, []byte("null")) && !bytes.Equal(v, []byte("[]"))
}

// askText is an overlay's wording of its ask; a panic words none.
func askText(fn func(string, json.RawMessage) string, key string, v json.RawMessage) (text string) {
	defer func() {
		if r := recover(); r != nil {
			text = ""
		}
	}()
	return fn(key, v)
}

// markdownMarks drops the marks a plain one-line reason would show literally.
var markdownMarks = strings.NewReplacer("#", "", "*", "", "_", "", "`", "", ">", "")

func parseTime(s *string) *time.Time {
	if s == nil {
		return nil
	}
	t, err := time.Parse(time.RFC3339, *s)
	if err != nil {
		return nil
	}
	return &t
}

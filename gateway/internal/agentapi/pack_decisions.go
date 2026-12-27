package agentapi

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"regexp"
	"strings"

	"github.com/RapidataAI/poseidon-core/gateway/internal/chatstore"
	gwpacks "github.com/RapidataAI/poseidon-core/gateway/internal/packs"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
)

// PackDecisionRelay injects a decided pack proposal into the chat that proposed it.
const PackDecisionRelay = "pack-decision"

var packDecisionOpening = regexp.MustCompile("^Pack proposal \\d+ on `")

// IsPackDecisionPrompt matches the prompts PackDecisions injects, so their echo never shows as a user turn.
func IsPackDecisionPrompt(text string) bool {
	return packDecisionOpening.MatchString(strings.TrimSpace(text))
}

// PackDecisions settles agents' pack proposals for a person and tells the proposing chat.
type PackDecisions struct {
	Store *gwpacks.Store
	Chats *ChatPoint
	Image gwpacks.ImageTree
}

// Decide approves or rejects proposal rev of pack as by, who may publish it. An outdated approval
// still tells the chat, and returns gwpacks.ErrOutdated.
func (d *PackDecisions) Decide(ctx context.Context, pack string, rev int64, by moduleapi.Person, approve bool,
	reason string) (gwpacks.Revision, error) {
	proposal, applied, err := d.Store.Decide(ctx, pack, rev,
		gwpacks.Author{ID: by.ID, Kind: gwpacks.KindHuman}, approve, d.Image)
	if err != nil && !errors.Is(err, gwpacks.ErrOutdated) {
		return proposal, err
	}
	d.tell(ctx, proposal, applied, by, reason)
	return proposal, err
}

func (d *PackDecisions) tell(ctx context.Context, p, applied gwpacks.Revision, decider moduleapi.Person, reason string) {
	by := cmp.Or(decider.Email, decider.Name)
	if p.Vessel == "" || d.Chats == nil || d.Chats.Vessel == nil || d.Chats.Prompts == nil {
		return
	}
	head := fmt.Sprintf("Pack proposal %d on `%s`", p.Rev, p.Pack)
	var prompt, note string
	action := chatstore.MsgAction{Pack: p.Pack, Rev: p.Rev}
	switch p.State {
	case gwpacks.StateApproved:
		prompt = fmt.Sprintf("%s was approved by %s and is live as revision %d. Sessions started from now on load it.",
			head, by, applied.Rev)
		note, action.Kind, action.Rev = fmt.Sprintf("%s approved by %s: live as r%d", head, by, applied.Rev),
			chatstore.ActionPackApproved, applied.Rev
	case gwpacks.StateOutdated:
		prompt = head + " could not be applied: the pack changed the same files since it was proposed. " +
			"Read the pack again and propose anew if the change is still needed."
		note, action.Kind = head+" is outdated: the pack changed since", chatstore.ActionPackOutdated
	default:
		prompt = fmt.Sprintf("%s was rejected by %s. Nothing changed.", head, by)
		if r := strings.TrimSpace(reason); r != "" {
			prompt += " Their reason: " + r
		}
		note, action.Kind = fmt.Sprintf("%s rejected by %s", head, by), chatstore.ActionPackRejected
	}
	if decider.ID != p.AuthorID {
		prompt += " Tell " + p.AuthorEmail + "."
	}
	if err := d.Chats.Prompts.EnqueuePanePrompt(ctx, p.Vessel, p.SessionKey, prompt, PackDecisionRelay); err != nil {
		slog.WarnContext(ctx, "pack decision: waking the proposing chat failed", "pack", p.Pack, "rev", p.Rev, "err", err)
	}
	v, err := d.Chats.Vessel(ctx, p.Vessel)
	if err != nil || v == nil {
		return
	}
	recordAction(ctx, d.Chats.Rec, v, p.SessionKey, note, action)
}

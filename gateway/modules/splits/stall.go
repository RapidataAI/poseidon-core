package splits

import (
	"context"
	"fmt"
	"log/slog"
	"strings"

	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
)

// relayStalled names the notice a parent gets about a child that stopped before its first turn
// ended; the relay knows its echo by the opening plus the marker.
const (
	relayStalled     = "child-stalled"
	stalledOpening   = "Your child task "
	stalledMarker    = "before finishing a single turn"
	kindSpawnStalled = "spawn.stalled"
)

func isStalledEcho(text string) bool {
	return strings.HasPrefix(text, stalledOpening) && strings.Contains(text, stalledMarker)
}

// stallNotice tells a parent, once, that its child stopped with its brief unworked: such a
// child never reports up, so without this the parent waits on it forever.
type stallNotice struct {
	store  *Store
	chats  moduleapi.ChatPoint
	vessel func(ctx context.Context, name string) (*poseidonv1alpha1.Vessel, error)
}

func (n stallNotice) stopped(ctx context.Context, name string) {
	v, err := n.vessel(ctx, name)
	if err != nil || v == nil || !stalled(v) {
		return
	}
	parents, err := n.store.Parents(ctx, []string{name})
	if err != nil {
		slog.WarnContext(ctx, "splits: read the parent of a stalled child failed", "vessel", name, "err", err)
		return
	}
	parent := parents[name]
	if parent == "" {
		return
	}
	if done, err := n.store.WorkDone(ctx, name); err != nil || done {
		return
	}
	if claimed, err := n.store.MarkStallNoticed(ctx, name); err != nil || !claimed {
		if err != nil {
			slog.WarnContext(ctx, "splits: claim the stall notice failed", "vessel", name, "err", err)
		}
		return
	}
	note := fmt.Sprintf("%s stopped before finishing its first turn", name)
	if err := n.chats.Inject(ctx, moduleapi.ChatRef{Vessel: parent}, relayStalled, buildStalledPrompt(name, v),
		moduleapi.ShowNote(note, moduleapi.ChatAction{Kind: kindSpawnStalled, Ref: name})); err != nil {
		slog.WarnContext(ctx, "splits: tell the parent about a stalled child failed",
			"vessel", name, "parent", parent, "err", err)
		return
	}
	slog.InfoContext(ctx, "splits: told the parent its child stopped with no turn", "vessel", name, "parent", parent)
}

// stalled is a child at rest whose opening prompt never finished a turn, with nothing queued
// or asked that would bring it back by itself.
func stalled(v *poseidonv1alpha1.Vessel) bool {
	switch v.Status.Phase {
	case poseidonv1alpha1.VesselPhaseSleeping, poseidonv1alpha1.VesselPhaseFailed:
	default:
		return false
	}
	return v.SeedTurnPending() && len(v.Status.PendingPrompts) == 0 && len(v.Status.PendingQuestions) == 0
}

func buildStalledPrompt(child string, v *poseidonv1alpha1.Vessel) string {
	state := "went to sleep"
	if v.Status.Phase == poseidonv1alpha1.VesselPhaseFailed {
		state = "failed"
		if reason := v.Status.FailureReason; reason != "" {
			state = "failed (" + reason + ")"
		}
	}
	return fmt.Sprintf("%s%s %s %s on the brief you gave it, so it may have done little or none of "+
		"the work and will not report back on its own.\n\nWake it with POST /agent/message (target %q) telling it "+
		"to start from its seed prompt, or take the leg back yourself if it keeps stopping.\n",
		stalledOpening, child, state, stalledMarker, child)
}

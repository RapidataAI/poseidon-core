package agentapi

import (
	"context"
	"fmt"
	"log/slog"
	"runtime/debug"
	"time"

	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"
	"github.com/RapidataAI/poseidon-core/gateway/internal/extpoints"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
	"github.com/RapidataAI/poseidon-core/pkg/obs"
)

// turnEndTimeout bounds everything the modules' hooks do for one turn end; perHookTimeout caps
// any single module hook so one hung callback cannot starve the rest.
const (
	turnEndTimeout = 30 * time.Second
	perHookTimeout = 10 * time.Second
)

// turnEndHooks are the running modules' turn-end hooks; *extpoints.Chats is one.
type turnEndHooks interface {
	TurnEnds() []extpoints.NamedTurnEnd
	Metrics() *obs.GatewayMetrics
}

// endTurn runs every module's turn-end hook detached from the HTTP request, bounded by turnEndTimeout
// so a slow or hung hook cannot stall the agent activity callback or starve subsequent modules.
func (h *ActivityStore) endTurn(ctx context.Context, v *poseidonv1alpha1.Vessel, sessionKey string, waiting bool) {
	if h.TurnEnds == nil || len(h.TurnEnds.TurnEnds()) == 0 || h.Chats == nil {
		return
	}
	source, externalKey, ok := chatSourceKey(v, sessionKey)
	if !ok {
		return
	}
	vesselName := v.Name
	go func() {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), turnEndTimeout)
		defer cancel()
		chat, found, err := h.Chats.ChatBySourceKey(ctx, source, externalKey)
		if err != nil {
			slog.WarnContext(ctx, "activity: resolve the chat for turn-end hooks failed", "vessel", vesselName, "err", err)
		}
		if !found {
			return
		}
		ev := moduleapi.TurnEnd{ChatID: chat.ID, Title: chat.Title, AuthorID: chat.AuthorID, AuthorEmail: chat.AuthorEmail, Waiting: waiting,
			Unlisted: chat.Unlisted || chat.Taint != ""}
		for _, hook := range h.TurnEnds.TurnEnds() {
			if ctx.Err() != nil {
				break
			}
			start := time.Now()
			hctx, hcancel := context.WithTimeout(ctx, perHookTimeout)
			outcome := runTurnEndBounded(hctx, hook.Module, hook.Hook, ev)
			hcancel()
			h.TurnEnds.Metrics().RecordModuleHook(ctx, hook.Module, "turn_end", outcome, time.Since(start))
		}
	}()
}

func runTurnEndBounded(ctx context.Context, module string, hook moduleapi.TurnEndHook, ev moduleapi.TurnEnd) string {
	done := make(chan error, 1)
	go func() {
		defer func() {
			if r := recover(); r != nil {
				done <- fmt.Errorf("panic: %v\n%s", r, debug.Stack())
			}
		}()
		hook(ctx, ev)
		done <- nil
	}()
	select {
	case err := <-done:
		if err != nil {
			slog.ErrorContext(ctx, "activity: turn-end hook failed", "module", module, "err", err)
			return obs.HookError
		}
		return obs.HookOK
	case <-ctx.Done():
		slog.WarnContext(ctx, "activity: turn-end hook timed out; abandoning", "module", module)
		return obs.HookTimeout
	}
}

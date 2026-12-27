package web

import (
	"cmp"
	"context"
	"log/slog"
	"slices"
	"sync"
	"time"

	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
	"github.com/RapidataAI/poseidon-core/pkg/obs"
)

const loginsTimeout = 2 * time.Second

// logins are the agent logins v mounts, one row per login each running module lists, the main ones first.
func (d *deps) logins(ctx context.Context, viewer moduleapi.Viewer, v *poseidonv1alpha1.Vessel) []moduleapi.Login {
	sources := d.ext.Logins()
	if len(sources) == 0 {
		return nil
	}
	vessel := moduleapi.LoginVessel{Name: v.Name, OwnerID: v.Spec.OwnerID, Sel: vesselSelection(v, v.ChatModel(v.Spec.Chat))}
	found := make([][]moduleapi.Login, len(sources))
	var wg sync.WaitGroup
	for i, src := range sources {
		if !d.opensModule(ctx, viewer.UserID, src.Module) {
			continue
		}
		wg.Go(func() {
			start := time.Now()
			rows, timedOut, err := runHookWithTimeout(ctx, loginsTimeout, func(hctx context.Context) ([]moduleapi.Login, error) {
				return src.Read(hctx, viewer, vessel)
			})
			outcome := obs.HookOK
			switch {
			case timedOut:
				outcome = obs.HookTimeout
			case err != nil:
				outcome = obs.HookError
			}
			d.ext.Metrics().RecordModuleHook(ctx, src.Module, "logins", outcome, time.Since(start))
			if outcome != obs.HookOK {
				slog.WarnContext(ctx, "session logins failed", "module", src.Module, "name", v.Name, "error", err, "timedOut", timedOut)
				return
			}
			for j := range rows {
				rows[j].Module = src.Module
			}
			found[i] = rows
		})
	}
	wg.Wait()
	out := slices.Concat(found...)
	slices.SortStableFunc(out, func(a, b moduleapi.Login) int {
		return cmp.Compare(boolRank(b.Main), boolRank(a.Main))
	})
	return out
}

func boolRank(b bool) int {
	if b {
		return 1
	}
	return 0
}

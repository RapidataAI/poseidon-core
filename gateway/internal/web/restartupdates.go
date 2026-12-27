package web

import (
	"context"
	"log/slog"
	"sort"
	"sync"
	"time"

	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"
	"github.com/RapidataAI/poseidon-core/gateway/internal/packs"
	"github.com/RapidataAI/poseidon-core/pkg/mcpspec"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
	"github.com/RapidataAI/poseidon-core/pkg/obs"
)

const restartReasonsTimeout = 2 * time.Second

// restartUpdates is what a restart of v would bring beyond its pack revisions: the MCP servers
// fresh adds or drops, a key server whose key was set after the pod started, and the reasons of the modules
// viewer may open.
func (d *deps) restartUpdates(ctx context.Context, viewer moduleapi.Viewer, v *poseidonv1alpha1.Vessel, fresh *poseidonv1alpha1.Snapshot) []packs.Update {
	if d.mcp == nil || v.Spec.Snapshot == nil || fresh == nil {
		return nil
	}
	now, err := d.mcp.Servers(ctx, fresh)
	if err != nil {
		slog.WarnContext(ctx, "packs: MCP servers of the newest packs unreadable", "name", v.Name, "error", err)
		return nil
	}
	var out []packs.Update
	if len(packs.Diff(v.Spec.Snapshot, fresh)) > 0 {
		if pinned, err := d.mcp.Servers(ctx, v.Spec.Snapshot); err == nil {
			out = append(out, serverDiff(pinned, now)...)
		}
	}
	if v.Status.Phase != poseidonv1alpha1.VesselPhaseRunning || v.Status.StartTime == nil {
		return out
	}
	started := v.Status.StartTime.Time
	baseLive := moduleapi.LiveVessel{Name: v.Name, OwnerID: v.Spec.OwnerID, Created: v.ReadCreationTime()}
	sources := d.ext.RestartReasons()
	found := make([][]packs.Update, len(sources)+1)
	var wg sync.WaitGroup
	wg.Go(func() { found[0] = d.keysSince(ctx, v.Spec.OwnerID, now, started) })
	for i, r := range sources {
		if !d.opensModule(ctx, viewer.UserID, r.Module) {
			continue
		}
		live := baseLive
		if owned := d.ext.Owned(r.Module); len(owned) > 0 && len(v.Annotations) > 0 {
			for _, k := range owned {
				if val, ok := v.Annotations[k]; ok {
					if live.Annotations == nil {
						live.Annotations = map[string]string{}
					}
					live.Annotations[k] = val
				}
			}
		}
		wg.Go(func() {
			start := time.Now()
			reasons, timedOut, err := runHookWithTimeout(ctx, restartReasonsTimeout, func(rctx context.Context) ([]moduleapi.RestartReason, error) {
				return r.Reasons(rctx, live, started)
			})
			outcome := obs.HookOK
			if err != nil || timedOut {
				if timedOut {
					outcome = obs.HookTimeout
				} else {
					outcome = obs.HookError
				}
				slog.WarnContext(ctx, "packs: restart reasons failed", "module", r.Module, "name", v.Name,
					"error", err, "timedOut", timedOut)
				d.ext.Metrics().RecordModuleHook(ctx, r.Module, "restart", outcome, time.Since(start))
				return
			}
			d.ext.Metrics().RecordModuleHook(ctx, r.Module, "restart", outcome, time.Since(start))
			for _, x := range reasons {
				found[i+1] = append(found[i+1], packs.Update{Change: x.Change, Server: x.Server})
			}
		})
	}
	wg.Wait()
	for _, f := range found {
		out = append(out, f...)
	}
	return out
}

func serverDiff(pinned, now map[string]mcpspec.Server) []packs.Update {
	var out []packs.Update
	for id, s := range now {
		if _, ok := pinned[id]; !ok {
			out = append(out, packs.Update{Pack: s.Pack, Change: "mcp-added", Server: s.DisplayTitle()})
		}
	}
	for id, s := range pinned {
		if _, ok := now[id]; !ok {
			out = append(out, packs.Update{Pack: s.Pack, Change: "mcp-removed", Server: s.DisplayTitle()})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Server < out[j].Server })
	return out
}

// keysSince lists the key servers owner's sessions now get every key for, one of them set after started.
func (d *deps) keysSince(ctx context.Context, owner string, servers map[string]mcpspec.Server, started time.Time) []packs.Update {
	if !d.secrets.Enabled() {
		return nil
	}
	entries, err := d.secrets.ListSessions(ctx, owner)
	if err != nil {
		slog.WarnContext(ctx, "packs: secrets unreadable for restart updates", "error", err)
		return nil
	}
	setAt := map[string]*time.Time{}
	for _, e := range entries {
		if e.Winning {
			setAt[e.Name] = e.SetAt
		}
	}
	return keyUpdates(servers, setAt, started)
}

// keyUpdates lists the servers whose every required key is in setAt, one of them set after started.
func keyUpdates(servers map[string]mcpspec.Server, setAt map[string]*time.Time, started time.Time) []packs.Update {
	var out []packs.Update
	for _, s := range servers {
		if len(s.Requires) == 0 {
			continue
		}
		complete, newer := true, false
		for _, name := range s.Requires {
			at, ok := setAt[name]
			complete = complete && ok
			newer = newer || ok && at != nil && at.After(started)
		}
		if complete && newer {
			out = append(out, packs.Update{Pack: s.Pack, Change: "mcp-key", Server: s.DisplayTitle()})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Server < out[j].Server })
	return out
}

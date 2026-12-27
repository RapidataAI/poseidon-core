package mcp

import (
	"context"
	"sort"
	"sync"
	"time"

	"golang.org/x/sync/errgroup"

	"github.com/RapidataAI/poseidon-core/gateway/modules/mcp/mcpgrant"
	"github.com/RapidataAI/poseidon-core/pkg/mcpspec"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
)

// connectedSince lists the oauth servers v's pinned packs ship that its owner connected after the
// pod started: the agent met them unauthenticated at launch and reconnects only on a restart.
func connectedSince(servers moduleapi.PackMCPIndex, vault moduleapi.SecretVault) moduleapi.RestartReasons {
	return func(ctx context.Context, v moduleapi.LiveVessel, podStart time.Time) ([]moduleapi.RestartReason, error) {
		pinned, ok, err := servers.ForVessel(ctx, v.Name)
		if err != nil || !ok {
			return nil, err
		}
		var (
			mu  sync.Mutex
			out []moduleapi.RestartReason
		)
		g, gctx := errgroup.WithContext(ctx)
		for _, s := range pinned {
			if s.Auth != mcpspec.AuthOAuth {
				continue
			}
			g.Go(func() error {
				st, err := mcpgrant.StatusStore(s, vault).Status(gctx, v.OwnerID)
				if err != nil {
					return err
				}
				if st.Connected && st.ConnectedAt != nil && st.ConnectedAt.After(podStart) {
					mu.Lock()
					out = append(out, moduleapi.RestartReason{Change: "mcp-connected", Server: s.DisplayTitle()})
					mu.Unlock()
				}
				return nil
			})
		}
		if err := g.Wait(); err != nil {
			return nil, err
		}
		sort.Slice(out, func(i, j int) bool { return out[i].Server < out[j].Server })
		return out, nil
	}
}

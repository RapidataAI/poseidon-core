package packs

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"

	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"
	"github.com/RapidataAI/poseidon-core/pkg/mcpspec"
	"github.com/RapidataAI/poseidon-core/pkg/packs"
	"github.com/RapidataAI/poseidon-core/pkg/sharedpolicy"
)

// MCPIndex answers which MCP servers a snapshot's packs ship, with the precedence a vessel's
// poseidon-init applies (packs.PlanMCP), so the gateway and the pod agree on every id.
type MCPIndex struct {
	Store    *Store
	Image    ImageTree
	Resolver *Resolver
	// Vessel finds a vessel for ForVessel; nil finds none.
	Vessel func(ctx context.Context, name string) (*poseidonv1alpha1.Vessel, error)
	// SharedPolicy resolves a vessel's shared policy for non-agent callers (dashboard/executors).
	SharedPolicy func(ctx context.Context, vessel, ownerID string) (*sharedpolicy.Policy, error)

	mu    sync.Mutex
	files map[string][]packs.MCPFile // "pack@rev"; a revision never changes
}

// Servers is snap's servers by id; a nil snapshot returns none.
func (x *MCPIndex) Servers(ctx context.Context, snap *poseidonv1alpha1.Snapshot) (map[string]mcpspec.Server, error) {
	if snap == nil {
		return map[string]mcpspec.Server{}, nil
	}
	refs := make([]poseidonv1alpha1.PackRef, 0, 1+len(snap.Packs))
	refs = append(refs, poseidonv1alpha1.PackRef{Name: string(packs.ScopePlatform)})
	refs = append(refs, snap.Packs...)
	ps := make([]packs.Pack, 0, len(refs))
	for _, ref := range refs {
		files, err := x.mcpFiles(ctx, ref.Name, ref.Rev)
		if errors.Is(err, packs.ErrNoRevision) && !Required(ref.Name) {
			continue // as Bundle does: an optional pack that is gone adds no servers
		}
		if err != nil {
			return nil, err
		}
		scope, _, _ := strings.Cut(ref.Name, "/")
		ps = append(ps, packs.Pack{Name: ref.Name, Scope: packs.Scope(scope), MCP: files})
	}
	installed, _ := packs.PlanMCP(ps)
	byPath := map[string]packs.MCPFile{}
	for _, p := range ps {
		for _, f := range p.MCP {
			byPath[f.Path] = f
		}
	}
	out := make(map[string]mcpspec.Server, len(installed))
	for _, m := range installed {
		s, err := mcpspec.Parse(m.ID, byPath[m.Path].Body)
		if err != nil {
			slog.WarnContext(ctx, "packs: unusable MCP server file", "pack", m.Pack, "error", err)
			continue
		}
		s.Pack = m.Pack
		out[m.ID] = s
	}
	return out, nil
}

// ForVessel is the servers vessel's pinned packs ship; ok is false when no vessel has the name.
func (x *MCPIndex) ForVessel(ctx context.Context, vessel string) (map[string]mcpspec.Server, bool, error) {
	if x.Vessel == nil {
		return nil, false, nil
	}
	v, err := x.Vessel(ctx, vessel)
	if err != nil || v == nil {
		return nil, false, err
	}
	pol := sharedpolicy.FromContext(ctx)
	if pol == nil && x.SharedPolicy != nil {
		pol, err = x.SharedPolicy(ctx, v.Name, v.Spec.OwnerID)
		if err != nil {
			return nil, false, err
		}
	}
	snap := v.Spec.Snapshot
	if pol != nil && !pol.Allowed(sharedpolicy.CapPersonalPacks) {
		snap = WithoutUserPacks(snap)
	}
	servers, err := x.Servers(ctx, snap)
	return servers, true, err
}

// ForUser is the servers userID's next session would get: their newest packs.
func (x *MCPIndex) ForUser(ctx context.Context, userID string) (map[string]mcpspec.Server, error) {
	s, err := x.Resolver.Resolve(ctx, userID)
	if err != nil {
		return nil, err
	}
	return x.Servers(ctx, s)
}

func (x *MCPIndex) mcpFiles(ctx context.Context, pack string, rev int64) ([]packs.MCPFile, error) {
	key := fmt.Sprintf("%s@%d", pack, rev)
	x.mu.Lock()
	files, ok := x.files[key]
	x.mu.Unlock()
	if ok {
		return files, nil
	}
	var tree packs.Tree
	switch {
	case rev == 0 && x.Image != nil:
		tree, _ = x.Image(pack)
	case rev > 0:
		t, _, err := x.Store.Tree(ctx, pack, rev)
		if err != nil {
			return nil, fmt.Errorf("packs: %s: %w", key, err)
		}
		tree = t
	}
	for path, body := range tree {
		name, ok := strings.CutPrefix(path, "mcp/")
		if !ok || strings.Contains(name, "/") || !strings.HasSuffix(name, ".yaml") {
			continue
		}
		files = append(files, packs.MCPFile{ID: strings.TrimSuffix(name, ".yaml"), Path: key + "/" + path, Body: body})
	}
	x.mu.Lock()
	if x.files == nil {
		x.files = map[string][]packs.MCPFile{}
	}
	x.files[key] = files
	x.mu.Unlock()
	return files, nil
}

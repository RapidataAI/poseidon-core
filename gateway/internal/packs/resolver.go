package packs

import (
	"context"
	"fmt"
	"log/slog"
	"sort"
	"strings"

	"github.com/jackc/pgx/v5"

	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"
)

// Resolver turns an owner into the snapshot their vessel boots with. A nil Resolver, or one
// with Enabled off (POSEIDON_PACKS_RESOLVE), returns nil: the vessel cannot boot until it pins.
type Resolver struct {
	Store   *Store
	Org     string // the org pack every vessel requires, e.g. "acme"
	Enabled bool
	// Pinned pins each pack's newest live store revision (POSEIDON_PACKS_STORE); a pack
	// with none, or Pinned off, stays rev 0: the image copy.
	Pinned bool
}

// ResolveOrUnpinned is Resolve for a caller that goes on without a snapshot: a vessel spawned without one is pinned
// by its first /agent/snapshot. An error is logged and nil.
func (r *Resolver) ResolveOrUnpinned(ctx context.Context, owner string) *poseidonv1alpha1.Snapshot {
	s, err := r.Resolve(ctx, owner)
	if err != nil {
		slog.WarnContext(ctx, "packs: resolve failed; no newer packs are pinned", "owner", owner, "error", err)
	}
	return s
}

// Resolve returns org, the owner's personal pack and their settings, read in one REPEATABLE
// READ transaction; nil when packs are off. An org pack without a revision is pinned at rev 0, the image copy.
func (r *Resolver) Resolve(ctx context.Context, owner string) (*poseidonv1alpha1.Snapshot, error) {
	if r == nil || !r.Enabled || r.Org == "" {
		return nil, nil
	}
	tx, err := r.Store.db.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return nil, fmt.Errorf("packs: resolve %s: %w", owner, err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	q := r.Store.q.WithTx(tx)
	st, err := settings(ctx, q, owner)
	if err != nil {
		return nil, fmt.Errorf("packs: resolve %s: %w", owner, err)
	}
	s := snapshotFor(r.Org, st)
	if !r.Pinned {
		return s, nil
	}
	names := make([]string, 0, len(s.Packs)+1)
	for _, p := range s.Packs {
		names = append(names, p.Name)
	}
	mine := UserPack(owner)
	if mine != "" {
		names = append(names, mine)
	}
	live, err := latestLiveMap(ctx, q, names)
	if err != nil {
		return nil, fmt.Errorf("packs: read revisions for %s: %w", owner, err)
	}
	for i, p := range s.Packs {
		if rev, ok := live[p.Name]; ok {
			s.Packs[i].Rev, s.Packs[i].SHA256 = rev.Rev, rev.SHA256
		}
	}
	// A user pack has no image copy to fall back on, so it is pinned only once it has a revision.
	if rev, ok := live[mine]; ok {
		s.Packs = append(s.Packs, poseidonv1alpha1.PackRef{Name: mine, Rev: rev.Rev, SHA256: rev.SHA256})
		sort.Slice(s.Packs, func(i, j int) bool { return s.Packs[i].Name < s.Packs[j].Name })
	}
	return s, nil
}

func snapshotFor(org string, st Settings) *poseidonv1alpha1.Snapshot {
	s := &poseidonv1alpha1.Snapshot{Packs: []poseidonv1alpha1.PackRef{{Name: "org/" + org}}}
	if st != (Settings{}) {
		s.Settings = &poseidonv1alpha1.UserSettings{
			OutputStyle: st.OutputStyle, NotifyTerminal: st.NotifyTerminal,
			DisableAutoCompact: st.DisableAutoCompact, AutoCompactWindow: st.AutoCompactWindow,
			ProgressUpdates: st.ProgressUpdates,
		}
	}
	return s
}

// Update is one way a fresh resolve differs from a vessel's pinned snapshot.
type Update struct {
	Pack string `json:"pack,omitempty"`
	// Change is newer | added | removed | settings for a pack; mcp-added | mcp-removed | mcp-key
	// or a module's own kind for an MCP server, named by Server.
	Change string `json:"change"`
	Server string `json:"server,omitempty"`
	From   int64  `json:"from,omitempty"`
	To     int64  `json:"to,omitempty"`
}

// Diff lists what re-pinning to fresh would change; nil either side has nothing to update.
func Diff(pinned, fresh *poseidonv1alpha1.Snapshot) []Update {
	if pinned == nil || fresh == nil {
		return nil
	}
	old := map[string]int64{}
	for _, p := range pinned.Packs {
		old[p.Name] = p.Rev
	}
	var out []Update
	for _, p := range fresh.Packs {
		rev, ok := old[p.Name]
		switch {
		case !ok:
			out = append(out, Update{Pack: p.Name, Change: "added", To: p.Rev})
		case rev != p.Rev:
			out = append(out, Update{Pack: p.Name, Change: "newer", From: rev, To: p.Rev})
		}
		delete(old, p.Name)
	}
	for _, p := range pinned.Packs {
		if _, gone := old[p.Name]; gone {
			out = append(out, Update{Pack: p.Name, Change: "removed", From: p.Rev})
		}
	}
	var a, b poseidonv1alpha1.UserSettings
	if pinned.Settings != nil {
		a = *pinned.Settings
	}
	if fresh.Settings != nil {
		b = *fresh.Settings
	}
	if a != b {
		out = append(out, Update{Change: "settings"})
	}
	return out
}

// OrgName is the required org pack's handle; nil-safe.
func (r *Resolver) OrgName() string {
	if r == nil {
		return ""
	}
	return r.Org
}

// Required reports whether a pack must be present before the agent's first turn.
func Required(name string) bool { return strings.HasPrefix(name, "org/") }

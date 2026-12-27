package packs

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	"github.com/RapidataAI/poseidon-core/pkg/packs"
)

// ImportImage publishes each org pack baked into the image as its rev 1, unless the
// pack already has a revision. Idempotent across restarts and racing replicas.
func (s *Store) ImportImage(ctx context.Context, c *Catalog) ([]string, error) {
	if c == nil {
		return nil, nil
	}
	var imported []string
	for _, p := range c.packs {
		if p.Scope != packs.ScopeOrg {
			continue
		}
		if _, ok := c.ImageTree(p.Name); !ok {
			slog.WarnContext(ctx, "packs: image pack unreadable; skipping import", "pack", p.Name)
			continue
		}
		_, err := s.Publish(ctx, p.Name, 0, nil, Author{Kind: KindSystem},
			"import from image", c.ImageTree)
		var stale *StaleError
		switch {
		case errors.As(err, &stale):
		case err != nil:
			slog.WarnContext(ctx, "packs: import failed", "pack", p.Name, "error", err)
		default:
			imported = append(imported, p.Name)
		}
	}
	return imported, nil
}

// EnsureOrg seeds an empty rev 1 for org/<org> on a fresh store when the image carries a loaded
// platform pack and no baked org/<org>, so vessels boot without waiting for a non-existent import.
func (s *Store) EnsureOrg(ctx context.Context, org string, c *Catalog) (bool, error) {
	name := "org/" + org
	if !c.HasImage(string(packs.ScopePlatform)) || c.HasImage(name) {
		return false, nil
	}
	if !ValidPackName(name) {
		return false, fmt.Errorf("%w: %q is not an org or user pack", ErrInvalidPack, name)
	}
	rev, err := latestLive(ctx, s.q, name)
	if err != nil {
		return false, err
	}
	if rev > 0 {
		return false, nil
	}
	_, err = s.Publish(ctx, name, 0, nil, Author{Kind: KindSystem},
		"initialize empty org pack", c.ImageTree)
	if _, stale := errors.AsType[*StaleError](err); stale {
		return false, nil
	}
	if err != nil {
		// Another replica starting on the same fresh DB may have won the rev-1 race.
		if cur, rerr := latestLive(ctx, s.q, name); rerr == nil && cur > 0 {
			return false, nil
		}
		return false, err
	}
	return true, nil
}

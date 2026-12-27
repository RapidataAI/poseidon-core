package memory

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/RapidataAI/poseidon-core/gateway/modules/memory/sqlc"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
)

const (
	every = time.Hour
	// A dream is due once memory has this many revisions past the last one and this long has passed.
	minRevisions = 5
	minGap       = 24 * time.Hour
)

type dreamer struct {
	lessons *lessonStore
	shown   func() bool
	memory  moduleapi.MemoryPoint
	store   *store
	spawner moduleapi.Spawner
	model   string
	log     *slog.Logger
	now     func() time.Time
}

func (d *dreamer) run(ctx context.Context) {
	tick := time.NewTicker(every)
	defer tick.Stop()
	for {
		if err := d.pass(ctx); err != nil {
			d.log.WarnContext(ctx, "memory: dream pass failed", "err", err)
		}
		if err := d.lessons.sweep(ctx, d.shown(), d.now()); err != nil {
			d.log.WarnContext(ctx, "memory: lesson sweep failed", "err", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

// pass starts a dream for every owner whose memory is due; one who cannot run a session is skipped.
func (d *dreamer) pass(ctx context.Context) error {
	owners, err := d.memory.Owners(ctx)
	if err != nil {
		return err
	}
	last, err := d.store.last(ctx)
	if err != nil {
		return err
	}
	for _, o := range owners {
		if !due(o, last[o.UserID], d.now()) {
			continue
		}
		err := d.spawn(ctx, o)
		switch {
		case errors.Is(err, moduleapi.ErrNoCredentials):
		case err != nil:
			d.log.WarnContext(ctx, "memory: could not start a dream", "owner", o.UserID, "err", err)
		default:
			d.log.InfoContext(ctx, "memory: dream started", "owner", o.UserID, "rev", o.Rev)
		}
	}
	return nil
}

func due(o moduleapi.MemoryOwner, prev sqlc.Dream, now time.Time) bool {
	return o.Rev-prev.Rev >= minRevisions && now.Sub(prev.StartedAt.Time) >= minGap
}

func (d *dreamer) spawn(ctx context.Context, o moduleapi.MemoryOwner) error {
	_, err := d.spawner.Spawn(ctx, moduleapi.SpawnRequest{
		OwnerID: o.UserID, Prompt: brief, Title: "Memory dream",
		Harness: memoryHarness, Model: d.model, Effort: effort, Source: source, Profile: profile.Name,
		Chat: &moduleapi.SpawnChat{Archived: true, Required: true},
	}, func(ctx context.Context, tx pgx.Tx, s moduleapi.Spawned) error {
		return d.store.started(ctx, tx, o.UserID, o.Rev, s.VesselName)
	})
	return err
}

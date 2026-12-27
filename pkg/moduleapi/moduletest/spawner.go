package moduletest

import (
	"context"
	"fmt"
	"sync"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
)

// Spawner is a fake moduleapi.Spawner: it records refused and enqueued spawns, starts
// nothing, and hands back an ItemID and ChatID that name no real row.
type Spawner struct {
	// Err, when set, is what every Prepare and Spawn returns (a *moduleapi.SpawnError
	// for a refusal).
	Err error
	// ResumeErr, when set, is what a request naming Resume returns instead.
	ResumeErr error
	// DB, when set, runs Spawn's within in a real transaction on it, committed unless
	// within fails; nil passes within a nil tx.
	DB *pgxpool.Pool

	mu   sync.Mutex
	n    int
	reqs []moduleapi.SpawnRequest
}

// Requests returns the refused requests and the spawns made so far, in order. A plan
// whose Enqueue never ran is not one.
func (s *Spawner) Requests() []moduleapi.SpawnRequest {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]moduleapi.SpawnRequest(nil), s.reqs...)
}

func (s *Spawner) record(req moduleapi.SpawnRequest) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.reqs = append(s.reqs, req)
}

func (s *Spawner) name(req moduleapi.SpawnRequest) moduleapi.Spawned {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.n++
	out := moduleapi.Spawned{VesselName: fmt.Sprintf("node-%012x", s.n)}
	if req.Tracked != nil {
		out.CardID = fmt.Sprintf("00000000-0000-4000-8000-%012x", s.n)
	}
	if req.Chat != nil {
		out.ChatID = fmt.Sprintf("00000000-0000-4000-9000-%012x", s.n)
	}
	return out
}

// Prepare implements moduleapi.Spawner.
func (s *Spawner) Prepare(_ context.Context, req moduleapi.SpawnRequest) (moduleapi.SpawnPlan, error) {
	if s.Err != nil {
		s.record(req)
		return nil, s.Err
	}
	return &plan{s: s, req: req, spawned: s.name(req)}, nil
}

// Spawn implements moduleapi.Spawner.
func (s *Spawner) Spawn(ctx context.Context, req moduleapi.SpawnRequest,
	within func(ctx context.Context, tx pgx.Tx, sp moduleapi.Spawned) error,
) (moduleapi.Spawned, error) {
	s.record(req)
	if s.Err != nil {
		return moduleapi.Spawned{}, s.Err
	}
	if req.Resume != "" {
		if s.ResumeErr != nil {
			return moduleapi.Spawned{}, s.ResumeErr
		}
		return moduleapi.Spawned{VesselName: req.Resume}, nil
	}
	spawned := s.name(req)
	if within == nil {
		return spawned, nil
	}
	var err error
	if s.DB != nil {
		err = pgx.BeginFunc(ctx, s.DB, func(tx pgx.Tx) error { return within(ctx, tx, spawned) })
	} else {
		err = within(ctx, nil, spawned)
	}
	if err != nil {
		return moduleapi.Spawned{}, err
	}
	return spawned, nil
}

type plan struct {
	s       *Spawner
	req     moduleapi.SpawnRequest
	spawned moduleapi.Spawned
}

func (p *plan) VesselName() string { return p.spawned.VesselName }

func (p *plan) Enqueue(context.Context, pgx.Tx) (moduleapi.Spawned, error) {
	p.s.record(p.req)
	return p.spawned, nil
}

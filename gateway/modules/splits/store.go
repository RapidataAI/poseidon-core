package splits

import (
	"context"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/RapidataAI/poseidon-core/gateway/modules/splits/sqlc"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
)

// Subtask is one row of a proposal. An empty Model or Effort inherits the proposer's, an
// empty Machine is standard; Detached spawns a root of its own rather than a child.
type Subtask struct {
	Repo, Goal, SeedPrompt, Model, Effort, Machine string
	Detached                                       bool
}

// Proposal is a vessel's pending split.
type Proposal struct {
	Subtasks    []Subtask
	RequestedAt time.Time
}

// Decided is a vessel's latest approved or rejected split; By is empty for an auto-approval.
type Decided struct {
	Status string
	Auto   bool
	By     moduleapi.User
	At     time.Time
}

// Budget is how many children auto-approval spawned under a root, and the extra ones humans granted.
type Budget struct{ Spawned, Granted int }

// Store keeps the splits tables.
type Store struct {
	pool  *pgxpool.Pool
	users moduleapi.Users
}

// NewStore builds a Store over pool; users resolves who decided a split.
func NewStore(pool *pgxpool.Pool, users moduleapi.Users) *Store {
	return &Store{pool: pool, users: users}
}

func (s *Store) q() *sqlc.Queries { return sqlc.New(s.pool) }

// Record parks subtasks as vessel's pending split, superseding the one it had; replaced
// says one was.
func (s *Store) Record(ctx context.Context, vessel string, subs []Subtask) (replaced bool, err error) {
	err = pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		q := sqlc.New(tx)
		n, err := q.SupersedePending(ctx, vessel)
		if err != nil {
			return err
		}
		replaced = n > 0
		id, err := q.CreateDecomposition(ctx, vessel)
		if err != nil {
			return err
		}
		for i, sub := range subs {
			if err := q.InsertSubtask(ctx, sqlc.InsertSubtaskParams{
				DecompositionID: id, Repo: nullStr(sub.Repo), Goal: sub.Goal, SeedPrompt: nullStr(sub.SeedPrompt),
				Model: nullStr(sub.Model), Effort: nullStr(sub.Effort), Detached: sub.Detached, Ordinal: int32(i),
				Machine: nullStr(sub.Machine),
			}); err != nil {
				return err
			}
		}
		return nil
	})
	return replaced, err
}

// HasPending reports whether vessel has a split waiting on a decision.
func (s *Store) HasPending(ctx context.Context, vessel string) (bool, error) {
	return s.q().HasPending(ctx, vessel)
}

// MarkStallNoticed claims the one stall notice for child; false when it was already sent.
func (s *Store) MarkStallNoticed(ctx context.Context, child string) (bool, error) {
	n, err := s.q().MarkStallNoticed(ctx, child)
	return n > 0, err
}

// Pending returns the pending split of each of vessels that has one.
func (s *Store) Pending(ctx context.Context, vessels []string) (map[string]*Proposal, error) {
	if len(vessels) == 0 {
		return nil, nil
	}
	rows, err := s.q().PendingSubtasks(ctx, vessels)
	if err != nil {
		return nil, err
	}
	out := map[string]*Proposal{}
	for _, r := range rows {
		p := out[r.Vessel]
		if p == nil {
			p = &Proposal{RequestedAt: r.RequestedAt.Time}
			out[r.Vessel] = p
		}
		p.Subtasks = append(p.Subtasks, Subtask{Repo: deref(r.Repo), Goal: r.Goal, SeedPrompt: deref(r.SeedPrompt),
			Model: deref(r.Model), Effort: deref(r.Effort), Machine: deref(r.Machine), Detached: r.Detached})
	}
	return out, nil
}

type latestDecision struct {
	Vessel    string
	Status    string
	Auto      bool
	DecidedAt pgtype.Timestamptz
	DecidedBy pgtype.UUID
}

// Decisions returns the latest decided split of each tracked vessel among vessels that has one.
func (s *Store) Decisions(ctx context.Context, vessels []string) (map[string]Decided, error) {
	if len(vessels) == 0 {
		return nil, nil
	}
	q, err := s.pool.Query(ctx, `
		SELECT DISTINCT ON (d.vessel_name) d.vessel_name::text, d.status, d.auto, d.decided_at, d.decided_by
		FROM splits.decompositions d
		WHERE d.vessel_name = ANY($1) AND d.status IN ('approved', 'rejected')
		  AND EXISTS (SELECT 1 FROM public.work_v w WHERE w.vessel = d.vessel_name)
		ORDER BY d.vessel_name, d.decided_at DESC NULLS LAST, d.requested_at DESC`, vessels)
	if err != nil {
		return nil, err
	}
	rows, err := pgx.CollectRows(q, pgx.RowToStructByPos[latestDecision])
	if err != nil {
		return nil, err
	}
	var ids []string
	for _, r := range rows {
		if r.DecidedBy.Valid {
			ids = append(ids, formatUUID(r.DecidedBy))
		}
	}
	people := map[string]moduleapi.User{}
	if len(ids) > 0 && s.users != nil {
		if people, err = s.users.ByID(ctx, ids); err != nil {
			return nil, err
		}
	}
	out := make(map[string]Decided, len(rows))
	for _, r := range rows {
		d := Decided{Status: r.Status, Auto: r.Auto, At: r.DecidedAt.Time}
		if r.DecidedBy.Valid {
			d.By = people[formatUUID(r.DecidedBy)]
		}
		out[r.Vessel] = d
	}
	return out, nil
}

// MarkAuto counts vessel's pending split against the budget before it spawns anything.
func (s *Store) MarkAuto(ctx context.Context, vessel string) error {
	return s.q().MarkPendingAuto(ctx, vessel)
}

// Decide closes vessel's latest pending split; deciderID (a users.id) is "" for an auto-approval.
func (s *Store) Decide(ctx context.Context, vessel string, approved, auto bool, deciderID string, grant int) error {
	status := "rejected"
	if approved {
		status = "approved"
	}
	var by pgtype.UUID
	if id := strings.TrimSpace(deciderID); id != "" {
		if err := by.Scan(id); err != nil {
			return err
		}
	}
	return s.q().DecideLatest(ctx, sqlc.DecideLatestParams{Status: status, DecidedBy: by, Auto: auto,
		AutoGrant: int32(grant), Vessel: vessel})
}

// Place records child as the vessel parent's pending split spawned for sub, inside the spawn's tx.
func (s *Store) Place(ctx context.Context, tx pgx.Tx, parent, child string, sub Subtask) error {
	return sqlc.New(tx).PlaceChild(ctx, sqlc.PlaceChildParams{Repo: nullStr(sub.Repo), Goal: sub.Goal,
		SeedPrompt: nullStr(sub.SeedPrompt), Model: nullStr(sub.Model), Effort: nullStr(sub.Effort),
		Machine: nullStr(sub.Machine), Detached: sub.Detached, Child: child, Parent: parent})
}

// Parents returns the vessel each of vessels was spawned under; a root is absent.
func (s *Store) Parents(ctx context.Context, vessels []string) (map[string]string, error) {
	if len(vessels) == 0 {
		return nil, nil
	}
	rows, err := s.q().Parents(ctx, vessels)
	if err != nil {
		return nil, err
	}
	out := make(map[string]string, len(rows))
	for _, r := range rows {
		out[r.Child] = r.Parent
	}
	return out, nil
}

// Lineages returns each of vessels' parent and the root of its tree; a root is absent.
func (s *Store) Lineages(ctx context.Context, vessels []string) (map[string]moduleapi.Lineage, error) {
	if len(vessels) == 0 {
		return nil, nil
	}
	rows, err := s.q().Lineages(ctx, vessels)
	if err != nil {
		return nil, err
	}
	out := make(map[string]moduleapi.Lineage, len(rows))
	for _, r := range rows {
		out[r.Child] = moduleapi.Lineage{Parent: r.Parent, Feature: r.Root}
	}
	return out, nil
}

// Root walks up from vessel to the root of its tree and reports how deep vessel sits.
func (s *Store) Root(ctx context.Context, vessel string) (root string, depth int, err error) {
	r, err := s.q().Root(ctx, sqlc.RootParams{Vessel: vessel, MaxDepth: MaxFeatureDepth + 4})
	if err != nil {
		return vessel, 0, err
	}
	return r.Root, int(r.Depth), nil
}

// Tree returns every vessel under root, root included.
func (s *Store) Tree(ctx context.Context, root string) ([]string, error) {
	rows, err := s.q().Tree(ctx, root)
	if err != nil {
		return nil, err
	}
	out := make([]string, 0, len(rows))
	for _, r := range rows {
		out = append(out, r.Name)
	}
	return out, nil
}

// ChildStates returns the work-state of each tracked child of parent.
func (s *Store) ChildStates(ctx context.Context, parent string) ([]string, error) {
	kids, err := s.q().Children(ctx, parent)
	if err != nil || len(kids) == 0 {
		return nil, err
	}
	rows, err := s.pool.Query(ctx, `SELECT work_state FROM public.work_v WHERE vessel = ANY($1)`, kids)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// WorkDone reports whether vessel's tracked work-state is done.
func (s *Store) WorkDone(ctx context.Context, vessel string) (bool, error) {
	var done bool
	err := s.pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM public.work_v WHERE vessel = $1 AND work_state = $2)`,
		vessel, string(moduleapi.WorkDone)).Scan(&done)
	return done, err
}

// IsChild reports whether child is a direct, non-detached child of parent.
func (s *Store) IsChild(ctx context.Context, parent, child string) (bool, error) {
	parents, err := s.Parents(ctx, []string{child})
	return parents[child] == parent && parent != "", err
}

// Budget reads root's auto-approval budget.
func (s *Store) Budget(ctx context.Context, root string) (Budget, error) {
	b, err := s.q().Budget(ctx, root)
	return Budget{Spawned: int(b.Spawned), Granted: int(b.Granted)}, err
}

func nullStr(s string) *string {
	if s = strings.TrimSpace(s); s == "" {
		return nil
	}
	return &s
}

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

func formatUUID(u pgtype.UUID) string {
	v, err := u.Value()
	if err != nil || v == nil {
		return ""
	}
	return v.(string)
}

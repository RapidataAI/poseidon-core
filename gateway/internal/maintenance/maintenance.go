// Package maintenance is the admin-only switch that keeps everyone else out of Poseidon while
// its database is copied. One Postgres row, so both gateway replicas agree within cacheTTL.
package maintenance

import (
	"context"
	"errors"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
	"sigs.k8s.io/controller-runtime/pkg/client"

	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"
	"github.com/RapidataAI/poseidon-core/gateway/internal/db"
	"github.com/RapidataAI/poseidon-core/gateway/internal/db/sqlc"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
)

// errFixed refuses Set on a nil or Fixed Store, which has no switch to move.
var errFixed = errors.New("maintenance: switch is fixed")

// cacheTTL bounds how long another replica keeps answering with the switch's old position.
const cacheTTL = 5 * time.Second

// DefaultMessage is what a refused person reads when the admin left the message empty.
const DefaultMessage = "Poseidon is down for maintenance while it moves to a new cluster."

// State is the switch. ChangedBy and ChangedAt are the last on/off flip: while On, who turned
// it on and from when an admin's changes may not survive the move.
type State struct {
	On        bool       `json:"on"`
	Message   string     `json:"message"`
	EndsAt    *time.Time `json:"endsAt,omitempty"`
	ChangedBy string     `json:"changedBy,omitempty"`
	ChangedAt time.Time  `json:"changedAt"`
}

// Notice is what a refused person is told.
func (s State) Notice() string {
	msg := strings.TrimSpace(s.Message)
	if msg == "" {
		msg = DefaultMessage
	}
	if s.EndsAt != nil {
		msg += " Expected back by " + s.EndsAt.UTC().Format("Mon 2 Jan 15:04 UTC") + "."
	}
	return msg
}

// Refused is a non-admin kept out while maintenance is on; its text is what they are told.
type Refused struct{ Notice string }

func (e *Refused) Error() string { return e.Notice }

func (e *Refused) Unwrap() error { return moduleapi.ErrMaintenance }

// Permits answers permission checks (authz.Service); Check asks it for moduleapi.PermManageMaintenance.
type Permits interface {
	Can(ctx context.Context, userID string, p moduleapi.Permission) bool
}

// Store reads and flips the switch. A nil Store, as in a harness that wires none, is always off.
type Store struct {
	q      *sqlc.Queries
	policy Permits
	// SharedVessel reports whether a vessel is shared beyond its owner (drops admin maintenance exemption).
	SharedVessel func(ctx context.Context, vessel, ownerID string) (bool, error)

	mu      sync.Mutex
	cached  State
	fetched time.Time
	pinned  bool
}

// New builds a Store over the gateway database.
func New(database *db.DB, policy Permits) *Store {
	return &Store{q: sqlc.New(database.Pool), policy: policy}
}

// Fixed is a Store whose switch stays at st.
func Fixed(st State, policy Permits) *Store { return &Store{policy: policy, cached: st, pinned: true} }

// State is the switch as of at most cacheTTL ago. A failed read keeps the last one it knew.
func (s *Store) State(ctx context.Context) State {
	if s == nil {
		return State{}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.pinned {
		return s.cached
	}
	if !s.fetched.IsZero() && time.Since(s.fetched) < cacheTTL {
		return s.cached
	}
	row, err := s.q.GetMaintenance(ctx)
	if err != nil {
		slog.WarnContext(ctx, "maintenance: reading the switch failed; keeping the last state", "err", err, "on", s.cached.On)
		return s.cached
	}
	s.cached, s.fetched = fromRow(row), time.Now()
	return s.cached
}

// Set moves the switch and returns its state before and after.
func (s *Store) Set(ctx context.Context, on bool, message string, endsAt *time.Time, by string) (prev, next State, err error) {
	if s == nil || s.pinned {
		return State{}, State{}, errFixed
	}
	before, err := s.q.GetMaintenance(ctx)
	if err != nil {
		return State{}, State{}, err
	}
	ends := pgtype.Timestamptz{}
	if endsAt != nil {
		ends = pgtype.Timestamptz{Time: *endsAt, Valid: true}
	}
	row, err := s.q.SetMaintenance(ctx, sqlc.SetMaintenanceParams{
		Enabled: on, Message: strings.TrimSpace(message), EndsAt: ends, ChangedBy: moduleapi.NormalizeEmail(by),
	})
	if err != nil {
		return State{}, State{}, err
	}
	s.mu.Lock()
	s.cached, s.fetched = fromRow(row), time.Now()
	s.mu.Unlock()
	return fromRow(before), fromRow(row), nil
}

// Check is nil, or a *Refused when maintenance is on and userID lacks core.manage-maintenance. A failed
// lookup refuses: while on, letting someone through is the costly mistake.
func (s *Store) Check(ctx context.Context, userID string) error {
	st := s.State(ctx)
	if !st.On {
		return nil
	}
	if userID = strings.TrimSpace(userID); userID != "" && s.policy != nil &&
		s.policy.Can(ctx, userID, moduleapi.PermManageMaintenance) {
		return nil
	}
	return &Refused{Notice: st.Notice()}
}

// Admits is Check for a switch position on the caller read with other facts, for a person whose
// core.manage-maintenance (manages) it already resolved.
func (s *Store) Admits(on, manages bool) bool {
	if s == nil {
		return true
	}
	if s.pinned {
		on = s.cached.On
	}
	return !on || manages
}

// Interrupter stops one chat's turn and drops the prompts queued ahead of the stop (vessel.Router).
type Interrupter interface {
	InterruptChat(ctx context.Context, name, chatID string) error
}

// StopOthers interrupts each turn a non-admin's running vessel has in flight, once, as maintenance
// turns on: every later call those vessels make is refused, so a running turn would work unseen.
func (s *Store) StopOthers(ctx context.Context, k8s client.Reader, namespace string, stop Interrupter) int {
	var list poseidonv1alpha1.VesselList
	if err := k8s.List(ctx, &list, client.InNamespace(namespace)); err != nil {
		slog.ErrorContext(ctx, "maintenance: listing vessels failed; running turns keep going", "err", err)
		return 0
	}
	stopped := 0
	for i := range list.Items {
		v := &list.Items[i]
		if v.Status.Phase != poseidonv1alpha1.VesselPhaseRunning {
			continue
		}
		if s.Check(ctx, v.Spec.OwnerID) == nil {
			if s.SharedVessel == nil {
				continue
			}
			if shared, err := s.SharedVessel(ctx, v.Name, v.Spec.OwnerID); err == nil && !shared {
				continue
			}
		}
		for _, chat := range chatIDs(v) {
			if !v.ChatTurnInFlight(chat) {
				continue
			}
			if err := stop.InterruptChat(ctx, v.Name, chat); err != nil {
				slog.WarnContext(ctx, "maintenance: interrupting a turn failed", "vessel", v.Name, "chat", chat, "err", err)
				continue
			}
			stopped++
		}
	}
	slog.InfoContext(ctx, "maintenance: interrupted the turns of non-admin vessels", "turns", stopped)
	return stopped
}

// chatIDs are the vessel's own chat and every chat recorded on it.
func chatIDs(v *poseidonv1alpha1.Vessel) []string {
	set := map[string]struct{}{}
	if v.Spec.Chat != "" {
		set[v.Spec.Chat] = struct{}{}
	}
	for id := range v.Status.Chats {
		set[id] = struct{}{}
	}
	return slices.Sorted(maps.Keys(set))
}

func fromRow(r sqlc.Maintenance) State {
	st := State{On: r.Enabled, Message: r.Message, ChangedBy: r.ChangedBy, ChangedAt: r.ChangedAt.Time}
	if r.EndsAt.Valid {
		t := r.EndsAt.Time
		st.EndsAt = &t
	}
	return st
}

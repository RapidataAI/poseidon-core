package moduletest

import (
	"context"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
)

// person upserts email as core does, naming them name, else their email.
func person(ctx context.Context, q interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}, email, name string) (string, error) {
	var id string
	err := q.QueryRow(ctx, `INSERT INTO public.users (email, display_name) VALUES ($1, $2)
		ON CONFLICT (email) DO UPDATE SET display_name = EXCLUDED.display_name RETURNING id::text`,
		moduleapi.NormalizeEmail(email), firstNonEmpty(name, email)).Scan(&id)
	return id, err
}

// track writes vessel's row as core's work record keeps a tracked vessel, then runs hook
// for it in the same transaction.
func track(t testing.TB, pool *pgxpool.Pool, ev moduleapi.WorkEvent, hook moduleapi.WorkHook) {
	t.Helper()
	ctx := context.Background()
	err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		owner, err := person(ctx, tx, ev.Owner.Email, ev.Owner.Name)
		if err != nil {
			return err
		}
		ev.Owner.ID = owner
		if _, err := tx.Exec(ctx, `INSERT INTO public.vessels (name, owner_id, work_state, card_id)
			VALUES ($1, $2, 'building', $3)`, ev.Vessel, owner, ev.CardID); err != nil {
			return err
		}
		return hook(ctx, tx, ev)
	})
	if err != nil {
		t.Fatalf("track %s: %v", ev.Vessel, err)
	}
}

// TrackWork makes vessel building tracked work owned by owner on a fresh card and runs hook
// for it, as core's mirror does with a module's work hook; it returns the card's id.
func TrackWork(t testing.TB, pool *pgxpool.Pool, vessel, owner, title string, hook moduleapi.WorkHook) string {
	t.Helper()
	id := uuid.NewString()
	track(t, pool, moduleapi.WorkEvent{CardID: id, Vessel: vessel, Origin: moduleapi.OriginMirror, Title: title,
		Owner: moduleapi.Person{Email: moduleapi.NormalizeEmail(owner), Name: owner}}, hook)
	return id
}

// StartWork starts card id on vessel for owner as core's Start does, then runs hook with
// OriginStart.
func StartWork(t testing.TB, pool *pgxpool.Pool, id, vessel, owner string, hook moduleapi.WorkHook) {
	t.Helper()
	track(t, pool, moduleapi.WorkEvent{CardID: id, Vessel: vessel, Origin: moduleapi.OriginStart, Title: "started",
		Owner: moduleapi.Person{Email: moduleapi.NormalizeEmail(owner), Name: owner}}, hook)
}

// SetWorkState sets vessel's work-state; "" untracks it.
func SetWorkState(t testing.TB, pool *pgxpool.Pool, vessel, state string) {
	t.Helper()
	if _, err := pool.Exec(context.Background(), `UPDATE public.vessels SET work_state = nullif($2, '') WHERE name = $1`,
		vessel, state); err != nil {
		t.Fatalf("work-state of %s: %v", vessel, err)
	}
}

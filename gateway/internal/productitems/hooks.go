package productitems

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"runtime/debug"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/RapidataAI/poseidon-core/gateway/internal/db/sqlc"
	"github.com/RapidataAI/poseidon-core/gateway/internal/extpoints"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
	"github.com/RapidataAI/poseidon-core/pkg/obs"
)

// hookTimeout bounds every statement a work hook runs inside core's transaction.
const hookTimeout = "2s"

// WorkHooks is the registry this store's tracking writes run; never nil.
func (s *Store) WorkHooks() *extpoints.WorkHooks { return s.hooks }

// runHooks runs every registered hook for ev inside tx, each in its own savepoint. A
// hook's error or panic rolls back only that hook: the core write always goes on.
func (s *Store) runHooks(ctx context.Context, tx pgx.Tx, ev moduleapi.WorkEvent) {
	for _, h := range s.hooks.Hooks() {
		start, outcome := time.Now(), obs.HookOK
		if err := runHook(ctx, tx, h.Hook, ev); err != nil {
			outcome = obs.HookError
			slog.WarnContext(ctx, "productitems: work hook failed; core write continues",
				"module", h.Module, "point", string(ev.Origin), "card", ev.CardID, "vessel", ev.Vessel, "err", err)
		}
		s.hooks.Metrics().RecordModuleHook(ctx, h.Module, string(ev.Origin), outcome, time.Since(start))
	}
}

// noCommitTx prevents a work hook from committing or rolling back core's savepoint directly.
type noCommitTx struct{ pgx.Tx }

var errHookTxControl = errors.New("productitems: work hook may not commit or roll back core's savepoint")

func (noCommitTx) Commit(context.Context) error   { return errHookTxControl }
func (noCommitTx) Rollback(context.Context) error { return errHookTxControl }

// runHook restores statement_timeout before releasing the savepoint: a SET LOCAL
// outlives a released savepoint, and only a rollback undoes it.
func runHook(ctx context.Context, tx pgx.Tx, hook moduleapi.WorkHook, ev moduleapi.WorkEvent) (err error) {
	var prev string
	if err := tx.QueryRow(ctx, `SELECT current_setting('statement_timeout')`).Scan(&prev); err != nil {
		return err
	}
	sp, err := tx.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("panic: %v\n%s", r, debug.Stack())
		}
		if err != nil {
			if rbErr := sp.Rollback(ctx); rbErr != nil {
				err = errors.Join(err, rbErr)
			}
			_, _ = tx.Exec(ctx, `SELECT set_config('statement_timeout', $1, true)`, prev)
		}
	}()
	if _, err := sp.Exec(ctx, `SET LOCAL statement_timeout = '`+hookTimeout+`'`); err != nil {
		return err
	}
	if err := hook(ctx, noCommitTx{sp}, ev); err != nil {
		return err
	}
	if _, err := sp.Exec(ctx, `SELECT set_config('statement_timeout', $1, true)`, prev); err != nil {
		return err
	}
	return sp.Commit(ctx)
}

// isConversation asks every conversation check whether vessel only hosts a conversation.
func (s *Store) isConversation(ctx context.Context, vessel string) (bool, error) {
	for _, c := range s.hooks.ConversationChecks() {
		start := time.Now()
		_, ok, err := runCheck(ctx, c.Check, vessel)
		outcome := obs.HookOK
		if err != nil {
			outcome = obs.HookError
		}
		s.hooks.Metrics().RecordModuleHook(ctx, c.Module, "conversation", outcome, time.Since(start))
		if err != nil {
			return false, fmt.Errorf("conversation check of %s: %w", c.Module, err)
		}
		if ok {
			return true, nil
		}
	}
	return false, nil
}

func runCheck(ctx context.Context, check moduleapi.ConversationCheck, vessel string) (chatID string, ok bool, err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("panic: %v", r)
		}
	}()
	return check(ctx, vessel)
}

// MoveWorkState writes vessel's work-state under a row lock, then runs change hooks outside
// the transaction only when the committed state changed. It returns the state before the write.
func (s *Store) MoveWorkState(ctx context.Context, vessel, state string, derived bool) (string, error) {
	state = strings.TrimSpace(state)
	if state == "" {
		return "", nil
	}
	var prev string
	err := pgx.BeginFunc(ctx, s.db.Pool, func(tx pgx.Tx) error {
		var cur *string
		err := tx.QueryRow(ctx, `SELECT work_state FROM vessels WHERE name = $1 FOR UPDATE`, vessel).Scan(&cur)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		if cur != nil {
			prev = *cur
		}
		if prev == "" || prev == state {
			return nil
		}
		return s.q.WithTx(tx).SetVesselWorkState(ctx, sqlc.SetVesselWorkStateParams{Name: vessel, WorkState: &state})
	})
	if err != nil {
		return prev, err
	}
	if prev != "" && prev != state {
		s.NotifyWorkChange(ctx, moduleapi.WorkChange{Vessel: vessel, From: prev, To: state, Derived: derived})
	}
	return prev, nil
}

// NotifyWorkChange runs every change hook for c once c moved; a hook's panic costs only its say.
func (s *Store) NotifyWorkChange(ctx context.Context, c moduleapi.WorkChange) {
	if c.To == "" || c.From == c.To {
		return
	}
	for _, h := range s.hooks.ChangeHooks() {
		start, outcome := time.Now(), obs.HookOK
		if err := runChangeHook(ctx, h.Hook, c); err != nil {
			outcome = obs.HookError
			slog.WarnContext(ctx, "productitems: work-state hook failed", "module", h.Module, "vessel", c.Vessel, "err", err)
		}
		s.hooks.Metrics().RecordModuleHook(ctx, h.Module, "state", outcome, time.Since(start))
	}
}

func runChangeHook(ctx context.Context, hook moduleapi.WorkChangeHook, c moduleapi.WorkChange) (err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("panic: %v\n%s", r, debug.Stack())
		}
	}()
	hook(ctx, c)
	return nil
}

const lineageTimeout = 3 * time.Second

// Lineages asks the lineage sources for names; ok is false when none runs. A failing
// or slow source is logged and skipped.
func (s *Store) Lineages(ctx context.Context, names []string) (out map[string]moduleapi.Lineage, ok bool) {
	if s == nil {
		return nil, false
	}
	srcs := s.hooks.Lineages()
	if len(srcs) == 0 || len(names) == 0 {
		return nil, len(srcs) > 0
	}
	out = map[string]moduleapi.Lineage{}
	for _, src := range srcs {
		start := time.Now()
		got, timedOut, err := readLineages(ctx, src.Lineages, names)
		outcome := obs.HookOK
		if err != nil || timedOut {
			if timedOut {
				outcome = obs.HookTimeout
			} else {
				outcome = obs.HookError
			}
			slog.WarnContext(ctx, "productitems: lineages failed", "module", src.Module, "err", err, "timedOut", timedOut)
		}
		s.hooks.Metrics().RecordModuleHook(ctx, src.Module, "lineage", outcome, time.Since(start))
		if err != nil || timedOut {
			continue
		}
		for k, v := range got {
			if _, seen := out[k]; !seen {
				out[k] = v
			}
		}
	}
	return out, true
}

func readLineages(ctx context.Context, l moduleapi.Lineages, names []string) (map[string]moduleapi.Lineage, bool, error) {
	lctx, cancel := context.WithTimeout(ctx, lineageTimeout)
	defer cancel()
	type result struct {
		val map[string]moduleapi.Lineage
		err error
	}
	ch := make(chan result, 1)
	go func() {
		var val map[string]moduleapi.Lineage
		var err error
		defer func() {
			if r := recover(); r != nil {
				val, err = nil, fmt.Errorf("panic: %v\n%s", r, debug.Stack())
			}
			ch <- result{val: val, err: err}
		}()
		val, err = l(lctx, slices.Clone(names))
	}()
	select {
	case res := <-ch:
		timedOut := res.err != nil && lctx.Err() == context.DeadlineExceeded && ctx.Err() == nil
		return res.val, timedOut, res.err
	case <-lctx.Done():
		select {
		case res := <-ch:
			timedOut := res.err != nil && lctx.Err() == context.DeadlineExceeded && ctx.Err() == nil
			return res.val, timedOut, res.err
		default:
		}
		return nil, lctx.Err() == context.DeadlineExceeded && ctx.Err() == nil, lctx.Err()
	}
}

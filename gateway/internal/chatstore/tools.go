package chatstore

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/RapidataAI/poseidon-core/gateway/internal/db/sqlc"
	"github.com/RapidataAI/poseidon-core/gateway/internal/tooluse"
)

// MaxToolEventsPage caps one read of a chat's tool calls.
const MaxToolEventsPage = 2000

// ToolEvent is one tool call an agent made in a chat, as "What I did" shows it. HasDetail says
// ToolEventDetail has the whole call.
type ToolEvent struct {
	ID         int64              `json:"id"`
	At         time.Time          `json:"at"`
	Tool       string             `json:"tool"`
	Verb       string             `json:"verb"`
	Target     string             `json:"target,omitempty"`
	Summary    string             `json:"summary,omitempty"`
	Result     string             `json:"result,omitempty"`
	Outcome    string             `json:"outcome,omitempty"`
	Additions  int                `json:"additions,omitempty"`
	Deletions  int                `json:"deletions,omitempty"`
	Plan       []tooluse.PlanItem `json:"plan,omitempty"`
	HasDetail  bool               `json:"hasDetail,omitempty"`
	DurationMs int                `json:"durationMs,omitempty"`
}

// RecordToolEvent stores one summarized tool call and returns it with its id and time.
func (s *Store) RecordToolEvent(ctx context.Context, chatID, tool string, step tooluse.Step) (ToolEvent, error) {
	cid, err := parseChatID(chatID)
	if err != nil {
		return ToolEvent{}, err
	}
	step = withoutNUL(step)
	var plan, detail []byte
	if step.Plan != nil {
		if plan, err = json.Marshal(step.Plan); err != nil {
			return ToolEvent{}, err
		}
	}
	if step.Detail != nil {
		if detail, err = json.Marshal(step.Detail); err != nil {
			return ToolEvent{}, err
		}
	}
	row, err := s.q.InsertChatToolEvent(ctx, sqlc.InsertChatToolEventParams{
		ChatID: cid, Tool: tool, Verb: step.Verb, Target: step.Target, Result: step.Result, Outcome: step.Outcome,
		Additions: int32(step.Additions), Deletions: int32(step.Deletions), Plan: plan, Detail: detail,
		DurationMs: int32(step.DurationMs), Summary: step.Summary,
	})
	if err != nil {
		return ToolEvent{}, err
	}
	return ToolEvent{
		ID: row.ID, At: row.At.Time, Tool: tool, Verb: step.Verb, Target: step.Target, Summary: step.Summary, Result: step.Result,
		Outcome: step.Outcome, Additions: step.Additions, Deletions: step.Deletions, Plan: step.Plan,
		HasDetail: step.Detail != nil, DurationMs: step.DurationMs,
	}, nil
}

// withoutNUL drops the NUL bytes Postgres refuses in text and jsonb (SQLSTATE 22P05), which a
// tool reading a binary file passes through.
func withoutNUL(step tooluse.Step) tooluse.Step {
	strip := func(s string) string { return strings.ReplaceAll(s, "\x00", "") }
	step.Verb, step.Target, step.Summary, step.Result = strip(step.Verb), strip(step.Target), strip(step.Summary), strip(step.Result)
	if step.Plan != nil {
		plan := make([]tooluse.PlanItem, len(step.Plan))
		for i, p := range step.Plan {
			p.Text = strip(p.Text)
			plan[i] = p
		}
		step.Plan = plan
	}
	if step.Detail != nil {
		d := *step.Detail
		d.Input, d.Output = strip(d.Input), strip(d.Output)
		if d.Diff != nil {
			d.Diff = make([]string, len(step.Detail.Diff))
			for i, l := range step.Detail.Diff {
				d.Diff[i] = strip(l)
			}
		}
		step.Detail = &d
	}
	return step
}

// ToolEvents reads a chat's tool calls after afterID, oldest first, at most limit of them.
func (s *Store) ToolEvents(ctx context.Context, chatID string, afterID int64, limit int) ([]ToolEvent, error) {
	cid, err := parseChatID(chatID)
	if err != nil {
		return nil, err
	}
	if limit <= 0 || limit > MaxToolEventsPage {
		limit = MaxToolEventsPage
	}
	rows, err := s.q.ListChatToolEvents(ctx, sqlc.ListChatToolEventsParams{ChatID: cid, ID: afterID, Limit: int32(limit)})
	if err != nil {
		return nil, err
	}
	out := make([]ToolEvent, 0, len(rows))
	for _, r := range rows {
		ev := ToolEvent{
			ID: r.ID, At: r.At.Time, Tool: r.Tool, Verb: r.Verb, Target: r.Target, Summary: r.Summary, Result: r.Result,
			Outcome: r.Outcome, Additions: int(r.Additions), Deletions: int(r.Deletions), HasDetail: r.HasDetail,
			DurationMs: int(r.DurationMs),
		}
		if len(r.Plan) > 0 {
			if err := json.Unmarshal(r.Plan, &ev.Plan); err != nil {
				return nil, fmt.Errorf("chatstore: decode plan of tool event %d: %w", r.ID, err)
			}
		}
		out = append(out, ev)
	}
	return out, nil
}

// ToolEventDetail reads the whole call behind one of a chat's tool steps; nil when the chat has no
// such step or the step has no more to show.
func (s *Store) ToolEventDetail(ctx context.Context, chatID string, id int64) (*tooluse.Detail, error) {
	cid, err := parseChatID(chatID)
	if err != nil {
		return nil, err
	}
	raw, err := s.q.GetChatToolEventDetail(ctx, sqlc.GetChatToolEventDetailParams{ChatID: cid, ID: id})
	if errors.Is(err, pgx.ErrNoRows) || (err == nil && len(raw) == 0) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var d tooluse.Detail
	if err := json.Unmarshal(raw, &d); err != nil {
		return nil, fmt.Errorf("chatstore: decode detail of tool event %d: %w", id, err)
	}
	return &d, nil
}

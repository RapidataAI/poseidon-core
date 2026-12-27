package claude

import (
	"context"
	"encoding/json"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/RapidataAI/poseidon-core/gateway/modules/claude/claudecred"
	"github.com/RapidataAI/poseidon-core/gateway/modules/claude/sqlc"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
)

// window is one rate-limit window. It reads the status line's snake_case and writes the dashboard's camelCase.
type window struct {
	UsedPercentage float64   `json:"usedPercentage"`
	ResetsAt       time.Time `json:"resetsAt,omitzero"`
}

// UnmarshalJSON takes resets_at as epoch seconds or an RFC 3339 string.
func (w *window) UnmarshalJSON(b []byte) error {
	var raw struct {
		UsedPercentage float64         `json:"used_percentage"`
		ResetsAt       json.RawMessage `json:"resets_at"`
	}
	if err := json.Unmarshal(b, &raw); err != nil {
		return err
	}
	w.UsedPercentage = raw.UsedPercentage
	w.ResetsAt = parseResetsAt(raw.ResetsAt)
	return nil
}

func parseResetsAt(raw json.RawMessage) time.Time {
	s := strings.Trim(strings.TrimSpace(string(raw)), `"`)
	if s == "" || s == "null" {
		return time.Time{}
	}
	if n, err := strconv.ParseFloat(s, 64); err == nil {
		return time.Unix(int64(n), 0).UTC()
	}
	if t, err := time.Parse(time.RFC3339, s); err == nil {
		return t.UTC()
	}
	return time.Time{}
}

// limits is the status line's rate_limits object; a window it left out stays nil.
type limits struct {
	FiveHour *window `json:"fiveHour,omitempty"`
	SevenDay *window `json:"sevenDay,omitempty"`
}

func (l *limits) UnmarshalJSON(b []byte) error {
	var raw struct {
		FiveHour *window `json:"five_hour"`
		SevenDay *window `json:"seven_day"`
	}
	if err := json.Unmarshal(b, &raw); err != nil {
		return err
	}
	l.FiveHour, l.SevenDay = raw.FiveHour, raw.SevenDay
	return nil
}

// empty reports a report without any window, which an API-key session sends.
func (l limits) empty() bool { return l.FiveHour == nil && l.SevenDay == nil }

// usage is the last report for one of the person's connected accounts.
type usage struct {
	limits
	ObservedAt time.Time `json:"observedAt"`
}

// recordUsage replaces the entry's usage with l.
func recordUsage(ctx context.Context, q *sqlc.Queries, secret, tokenID string, l limits) error {
	if l.empty() {
		return nil
	}
	p := sqlc.UpsertTokenUsageParams{SecretName: secret, TokenID: tokenID}
	p.FiveHourPercent, p.FiveHourResetsAt = windowColumns(l.FiveHour)
	p.SevenDayPercent, p.SevenDayResetsAt = windowColumns(l.SevenDay)
	return q.UpsertTokenUsage(ctx, p)
}

func windowColumns(w *window) (*float32, pgtype.Timestamptz) {
	if w == nil {
		return nil, pgtype.Timestamptz{}
	}
	pct := float32(w.UsedPercentage)
	return &pct, pgtype.Timestamptz{Time: w.ResetsAt, Valid: !w.ResetsAt.IsZero()}
}

// windows is u as a login's usage windows; nil without a report.
func (u usage) windows() []moduleapi.UsageWindow {
	var out []moduleapi.UsageWindow
	for _, w := range []struct {
		label string
		w     *window
	}{{"5h", u.FiveHour}, {"Week", u.SevenDay}} {
		if w.w != nil {
			out = append(out, moduleapi.UsageWindow{Label: w.label, Used: w.w.UsedPercentage / 100,
				ResetsAt: w.w.ResetsAt, ObservedAt: u.ObservedAt})
		}
	}
	return out
}

// readUsage is each of tokens' last usage, by token id.
func readUsage(ctx context.Context, q *sqlc.Queries, tokens []claudecred.Token) (map[string]usage, error) {
	ids := make([]string, len(tokens))
	for i, t := range tokens {
		ids[i] = t.ID
	}
	rows, err := q.ListTokenUsage(ctx, ids)
	if err != nil {
		return nil, err
	}
	out := make(map[string]usage, len(rows))
	for _, r := range rows {
		l := limits{
			FiveHour: windowFromColumns(r.FiveHourPercent, r.FiveHourResetsAt),
			SevenDay: windowFromColumns(r.SevenDayPercent, r.SevenDayResetsAt),
		}
		if !l.empty() {
			out[r.TokenID] = usage{limits: l, ObservedAt: r.ObservedAt.Time}
		}
	}
	return out, nil
}

// windowFromColumns is nil for a window that has reset since its reading, which no longer says anything.
func windowFromColumns(pct *float32, resets pgtype.Timestamptz) *window {
	if pct == nil || resets.Valid && resets.Time.Before(time.Now()) {
		return nil
	}
	w := &window{UsedPercentage: float64(*pct)}
	if resets.Valid {
		w.ResetsAt = resets.Time.UTC()
	}
	return w
}

package productitems

import (
	"context"
	"errors"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/RapidataAI/poseidon-core/gateway/internal/db/sqlc"
)

// PRWatch is a session subscribed to wake-ups for a PR it did not open (a pr_watches row).
type PRWatch struct {
	Vessel     string
	SessionKey string
	Provider   string
	Repo       string
	Number     int
	URL        string
	OwnerEmail string
	OwnerName  string
}

// WatchPR subscribes a vessel/session to wake-ups for (provider, repo, number), idempotently.
func (s *Store) WatchPR(ctx context.Context, w PRWatch) error {
	return s.q.UpsertPRWatch(ctx, sqlc.UpsertPRWatchParams{
		Vessel:     strings.TrimSpace(w.Vessel),
		SessionKey: strings.TrimSpace(w.SessionKey),
		Provider:   strings.TrimSpace(w.Provider),
		Repo:       strings.TrimSpace(w.Repo),
		Number:     int32(w.Number),
		Url:        strings.TrimSpace(w.URL),
	})
}

// UnwatchPR removes a vessel/session's watch on (provider, repo, number) and reports whether one existed.
func (s *Store) UnwatchPR(ctx context.Context, vesselName, sessionKey, provider, repo string, number int) (bool, error) {
	n, err := s.q.DeletePRWatch(ctx, sqlc.DeletePRWatchParams{
		Vessel:     strings.TrimSpace(vesselName),
		SessionKey: strings.TrimSpace(sessionKey),
		Provider:   strings.TrimSpace(provider),
		Repo:       strings.TrimSpace(repo),
		Number:     int32(number),
	})
	return n > 0, err
}

// PRWatchesByPR returns every active (non-gone) session watching (provider, repo, number).
func (s *Store) PRWatchesByPR(ctx context.Context, provider, repo string, number int) ([]PRWatch, error) {
	if strings.TrimSpace(repo) == "" || number <= 0 {
		return nil, nil
	}
	rows, err := s.q.ListPRWatchesByPR(ctx, sqlc.ListPRWatchesByPRParams{
		Provider: strings.TrimSpace(provider),
		Repo:     strings.TrimSpace(repo),
		Number:   int32(number),
	})
	if err != nil {
		return nil, err
	}
	out := make([]PRWatch, 0, len(rows))
	for _, r := range rows {
		out = append(out, PRWatch{
			Vessel:     r.Vessel,
			SessionKey: r.SessionKey,
			Provider:   r.Provider,
			Repo:       r.Repo,
			Number:     int(r.Number),
			URL:        r.Url,
			OwnerEmail: r.OwnerEmail,
			OwnerName:  r.OwnerName,
		})
	}
	return out, nil
}

// ConsumePRWatchesByPR atomically deletes and returns every active watcher of (provider, repo, number).
func (s *Store) ConsumePRWatchesByPR(ctx context.Context, provider, repo string, number int) ([]PRWatch, error) {
	if strings.TrimSpace(repo) == "" || number <= 0 {
		return nil, nil
	}
	rows, err := s.q.ConsumePRWatchesByPR(ctx, sqlc.ConsumePRWatchesByPRParams{
		Provider: strings.TrimSpace(provider),
		Repo:     strings.TrimSpace(repo),
		Number:   int32(number),
	})
	if err != nil {
		return nil, err
	}
	out := make([]PRWatch, 0, len(rows))
	for _, r := range rows {
		out = append(out, PRWatch{
			Vessel:     r.Vessel,
			SessionKey: r.SessionKey,
			Provider:   r.Provider,
			Repo:       r.Repo,
			Number:     int(r.Number),
			URL:        r.Url,
			OwnerEmail: r.OwnerEmail,
			OwnerName:  r.OwnerName,
		})
	}
	return out, nil
}

// VesselOwnerContact returns a mirrored vessel's owner email and display name, or empty strings when absent.
func (s *Store) VesselOwnerContact(ctx context.Context, vesselName string) (email, name string, err error) {
	if strings.TrimSpace(vesselName) == "" {
		return "", "", nil
	}
	row, err := s.q.GetVesselOwnerContact(ctx, vesselName)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", "", nil
	}
	return row.Email, row.Name, err
}

package productitems

import (
	"context"
	"errors"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/RapidataAI/poseidon-core/gateway/internal/db"
	"github.com/RapidataAI/poseidon-core/gateway/internal/db/sqlc"
)

// WorkStateByVessel returns a vessel's work-state. Empty string (nil error) when the
// vessel is not tracked work, which callers treat as "unknown".
func (s *Store) WorkStateByVessel(ctx context.Context, vesselName string) (string, error) {
	st, err := s.q.WorkStateByVessel(ctx, vesselName)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	return st, err
}

// PRsByVessel returns the pull requests a vessel is tracking; nil when it tracks none.
func (s *Store) PRsByVessel(ctx context.Context, vesselName string) ([]PR, error) {
	rows, err := s.q.ListPRsByVessel(ctx, vesselName)
	if err != nil {
		return nil, err
	}
	return prRefs(rows), nil
}

// ErrVesselNotMirrored is returned when a write keyed on a vessel name finds no
// vessels row. The write is lost, so callers must log it rather than swallow it.
var ErrVesselNotMirrored = errors.New("productitems: vessel is not mirrored")

// SetPRsByVessel replaces a vessel's tracked pull requests. An un-mirrored vessel is
// ErrVesselNotMirrored, so a dropped PR never logs as success.
func (s *Store) SetPRsByVessel(ctx context.Context, vesselName string, prs []PR) error {
	_, err := s.UpdatePRsByVessel(ctx, vesselName, func([]PR, string) ([]PR, string, error) {
		return prs, "", nil
	})
	return err
}

// VesselPRs pairs a vessel name with its decoded tracked PRs — the candidate set
// the GitHub-webhook matcher replays its (repo,number)/(repo,branch) match over.
type VesselPRs struct {
	Name string
	PRs  []PR
}

// VesselsByRepo returns every vessel tracking a PR in repo, with all its PRs; the
// caller replays the exact (repo, number) or (repo, branch) match over them.
func (s *Store) VesselsByRepo(ctx context.Context, repo string) ([]VesselPRs, error) {
	if strings.TrimSpace(repo) == "" {
		return nil, nil
	}
	rows, err := s.q.FindVesselsByRepo(ctx, repo)
	if err != nil {
		return nil, err
	}
	return groupByVessel(rows), nil
}

// VesselsWithUnmergedPRsOutsideOrg returns every mirrored vessel holding an open
// or closed-unmerged PR under an owner other than org — the sweep set for repos
// GitHub never webhooks, reopens included.
func (s *Store) VesselsWithUnmergedPRsOutsideOrg(ctx context.Context, org string) ([]VesselPRs, error) {
	if strings.TrimSpace(org) == "" {
		return nil, nil
	}
	rows, err := s.q.FindVesselsWithUnmergedPRsOutsideOrg(ctx, org)
	if err != nil {
		return nil, err
	}
	return groupByVessel(rows), nil
}

// VesselsWithUnmergedPRs is VesselsWithUnmergedPRsOutsideOrg under every owner: the sweep set
// of a gateway no webhook reaches.
func (s *Store) VesselsWithUnmergedPRs(ctx context.Context) ([]VesselPRs, error) {
	rows, err := s.q.FindVesselsWithUnmergedPRsOutsideOrg(ctx, "")
	if err != nil {
		return nil, err
	}
	return groupByVessel(rows), nil
}

// VesselsWithOpenPRs names every vessel holding an open PR.
func (s *Store) VesselsWithOpenPRs(ctx context.Context) ([]string, error) {
	return s.q.ListVesselsWithOpenPRs(ctx)
}

// WorkRecord is the core half of a card's business state: what the vessel's work is
// doing, whatever the board does with it.
type WorkRecord struct {
	CardID    string
	WorkState string
	PRs       []PR
}

// WorkRecordByVessel reads one vessel's work record. Zero value (no error) when
// the vessel isn't mirrored.
func (s *Store) WorkRecordByVessel(ctx context.Context, vesselName string) (WorkRecord, error) {
	if strings.TrimSpace(vesselName) == "" {
		return WorkRecord{}, nil
	}
	m, err := s.WorkRecordByVessels(ctx, []string{vesselName})
	if err != nil {
		return WorkRecord{}, err
	}
	return m[vesselName], nil
}

// WorkRecordByVessels batch-reads the work records of names, keyed by vessel name. No-op
// (nil) for no names.
func (s *Store) WorkRecordByVessels(ctx context.Context, names []string) (map[string]WorkRecord, error) {
	if len(names) == 0 {
		return nil, nil
	}
	work, err := s.vesselWork(ctx, names, true)
	if err != nil {
		return nil, err
	}
	out := make(map[string]WorkRecord, len(work))
	for name, w := range work {
		out[name] = WorkRecord{CardID: w.CardID, WorkState: w.Status, PRs: w.PRs}
	}
	return out, nil
}

// vesselWork reads names' vessels rows with their PRs in one query; trackedOnly skips conversations.
func (s *Store) vesselWork(ctx context.Context, names []string, trackedOnly bool) (map[string]ChatWork, error) {
	// Plain joined rows, not a per-vessel JSON aggregate: no correlated subquery, nothing to decode.
	rows, err := s.db.Pool.Query(ctx, `
		SELECT v.name, v.card_id, coalesce(v.work_state, ''), v.gone_at IS NOT NULL,
		  p.provider, p.repo, p.branch, p.number, p.session_key, p.head_sha, p.state, p.draft, p.url, p.verified
		FROM vessels v LEFT JOIN prs p ON p.vessel = v.name
		WHERE v.name = ANY($1) AND (NOT $2 OR v.work_state IS NOT NULL)
		ORDER BY v.name, p.position`, names, trackedOnly)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make(map[string]ChatWork, len(names))
	for rows.Next() {
		var name string
		var w ChatWork
		var cardID pgtype.UUID
		var provider, repo, branch, sessionKey, headSHA, state, url *string
		var number *int32
		var draft, verified *bool
		if err := rows.Scan(&name, &cardID, &w.Status, &w.Gone,
			&provider, &repo, &branch, &number, &sessionKey, &headSHA, &state, &draft, &url, &verified); err != nil {
			return nil, err
		}
		if prev, ok := out[name]; ok {
			w = prev
		} else {
			w.CardID = db.FormatUUID(cardID)
		}
		if repo != nil {
			w.PRs = append(w.PRs, PR{Provider: *provider, Repo: *repo, Branch: *branch, Number: int(*number),
				SessionKey: *sessionKey, HeadSHA: *headSHA, State: *state, Draft: *draft, URL: *url, Verified: *verified})
		}
		out[name] = w
	}
	return out, rows.Err()
}

// TrackedVesselNames returns the vessels among names that are tracked work.
func (s *Store) TrackedVesselNames(ctx context.Context, names []string) (map[string]bool, error) {
	if len(names) == 0 {
		return map[string]bool{}, nil
	}
	rows, err := s.db.Pool.Query(ctx, `
		SELECT name FROM vessels WHERE name = ANY($1) AND work_state IS NOT NULL`, names)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make(map[string]bool, len(names))
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, err
		}
		out[name] = true
	}
	return out, rows.Err()
}

// groupByVessel folds rows ordered by vessel into one entry per vessel.
func groupByVessel(rows []sqlc.Pr) []VesselPRs {
	var out []VesselPRs
	for i, r := range rows {
		if i == 0 || rows[i-1].Vessel != r.Vessel {
			out = append(out, VesselPRs{Name: r.Vessel})
		}
		last := &out[len(out)-1]
		last.PRs = append(last.PRs, prRef(r))
	}
	return out
}

func prRefs(rows []sqlc.Pr) []PR {
	out := make([]PR, 0, len(rows))
	for _, r := range rows {
		out = append(out, prRef(r))
	}
	return out
}

func prRef(r sqlc.Pr) PR {
	return PR{
		Provider: r.Provider, Repo: r.Repo, Number: int(r.Number), SessionKey: r.SessionKey, Branch: r.Branch,
		HeadSHA: r.HeadSha, State: r.State, Draft: r.Draft, URL: r.Url, Verified: r.Verified,
	}
}

// UpdatePRsByVessel read-modify-writes a vessel's tracked PRs and work-state in
// one transaction under the vessel row lock; fn must not touch the pool itself.
// It returns the work-state before the write; an empty next leaves it unchanged.
func (s *Store) UpdatePRsByVessel(ctx context.Context, vesselName string, fn func(prs []PR, workState string) ([]PR, string, error)) (string, error) {
	tx, err := s.db.Pool.Begin(ctx)
	if err != nil {
		return "", err
	}
	defer tx.Rollback(ctx)
	qtx := s.q.WithTx(tx)

	if _, err := qtx.LockVesselForPRs(ctx, vesselName); errors.Is(err, pgx.ErrNoRows) {
		return "", ErrVesselNotMirrored
	} else if err != nil {
		return "", err
	}
	rows, err := qtx.ListPRsByVessel(ctx, vesselName)
	if err != nil {
		return "", err
	}
	prev, err := qtx.WorkStateByVessel(ctx, vesselName)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return "", err
	}
	prs, next, err := fn(prRefs(rows), prev)
	if err != nil {
		return "", err
	}
	keep := sqlc.DeletePRsExceptParams{Vessel: vesselName, Providers: []string{}, Repos: []string{}, Numbers: []int32{}}
	for _, pr := range prs {
		keep.Providers = append(keep.Providers, pr.Provider)
		keep.Repos = append(keep.Repos, pr.Repo)
		keep.Numbers = append(keep.Numbers, int32(pr.Number))
	}
	if err := qtx.DeletePRsExcept(ctx, keep); err != nil {
		return "", err
	}
	for i, pr := range prs {
		if err := qtx.UpsertPR(ctx, sqlc.UpsertPRParams{
			Vessel: vesselName, Provider: pr.Provider, Repo: pr.Repo, Number: int32(pr.Number), SessionKey: pr.SessionKey, Branch: pr.Branch,
			HeadSha: pr.HeadSHA, State: pr.State, Draft: pr.Draft, Url: pr.URL, Verified: pr.Verified, Position: int32(i),
		}); err != nil {
			return "", err
		}
	}
	if next = strings.TrimSpace(next); next != "" {
		if err := qtx.SetVesselWorkState(ctx, sqlc.SetVesselWorkStateParams{Name: vesselName, WorkState: &next}); err != nil {
			return "", err
		}
	}
	return prev, tx.Commit(ctx)
}

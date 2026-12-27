// Package mcpchanges holds write tool calls to an oauth MCP server as change sets until the account
// owner approves them; only then does the gateway send the stored calls upstream, at most once.
package mcpchanges

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/RapidataAI/poseidon-core/gateway/modules/mcp/sqlc"
)

// Change-set states.
const (
	StatePending   = "pending"
	StateApproved  = "approved"
	StateRejected  = "rejected"
	StateExpired   = "expired"
	StateExecuted  = "executed"
	StateFailed    = "failed"
	StateWithdrawn = "withdrawn"
)

// PendingTTL is how long a change set waits for its owner; joining calls do not extend it. It ends at all so that
// a late click cannot send a mail or an invite everyone forgot.
const PendingTTL = 14 * 24 * time.Hour

// ErrNotFound is an id that resolves to no change set, or one the caller may not touch.
var ErrNotFound = errors.New("mcpchanges: not found")

// Set is one change set: the write calls one chat asked of one server, decided as a whole.
type Set struct {
	ID           int64
	VesselName   string
	SessionKey   string
	OwnerID      string
	ProposedBy   string // the teammate whose session proposed the set to OwnerID; "" for the owner's own
	ServerID     string
	ServerTitle  string
	MCPURL       string
	State        string
	Summary      string
	SHA256       string
	DecidedBy    string
	DecidedAt    *time.Time
	RejectReason string
	CreatedAt    time.Time
	ExpiresAt    time.Time
	FinishedAt   *time.Time
	CallCount    int
	// Calls are loaded by Get only.
	Calls []Call
}

// Call is one held tools/call. Arguments are the client's bytes, verbatim.
type Call struct {
	Seq        int
	Tool       string
	ToolTitle  string
	Arguments  string
	Result     *string
	IsError    bool
	ExecutedAt *time.Time
}

// Hold is one write call to park.
type Hold struct {
	VesselName  string
	SessionKey  string
	OwnerID     string
	ProposedBy  string
	ServerID    string
	ServerTitle string
	MCPURL      string
	Tool        string
	ToolTitle   string
	Arguments   string
}

// Store is the change-set table.
type Store struct {
	pool *pgxpool.Pool
	now  func() time.Time
}

// New wraps the gateway database.
func New(pool *pgxpool.Pool) *Store { return &Store{pool: pool, now: time.Now} }

// Hash is the binding an approval must carry: sha256 over the server and every call's tool and
// arguments, in order, each length-prefixed so no two different sets can concatenate alike.
func Hash(server string, calls []Call) string {
	h := sha256.New()
	field := func(v string) {
		h.Write([]byte(strconv.Itoa(len(v)) + ":" + v))
	}
	field(server)
	for _, c := range calls {
		field(c.Tool)
		field(c.Arguments)
	}
	return hex.EncodeToString(h.Sum(nil))
}

// Hold parks a call, joining the chat's pending set for that server when there is one. It returns
// the set (with its calls), the call's 1-based position, and the id of a set it found lapsed (or 0).
func (s *Store) Hold(ctx context.Context, in Hold) (*Set, int, int64, error) {
	for attempt := 0; ; attempt++ {
		set, seq, lapsed, err := s.hold(ctx, in)
		var pgErr *pgconn.PgError
		if attempt == 0 && errors.As(err, &pgErr) && pgErr.Code == "23505" {
			continue // a concurrent first call created the set; join it
		}
		return set, seq, lapsed, err
	}
}

func (s *Store) hold(ctx context.Context, in Hold) (*Set, int, int64, error) {
	owner, proposer := strings.TrimSpace(in.OwnerID), strings.TrimSpace(in.ProposedBy)
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return nil, 0, 0, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	q := sqlc.New(tx)
	var lapsed int64
	row, err := q.LockPendingMCPChangeSet(ctx, sqlc.LockPendingMCPChangeSetParams{
		VesselName: in.VesselName, SessionKey: in.SessionKey, ServerID: in.ServerID, OwnerID: owner})
	if err == nil && (!row.ExpiresAt.Time.After(s.now()) || row.ProposedBy != proposer || row.McpUrl != in.MCPURL) {
		if err := q.ExpireMCPChangeSet(ctx, row.ID); err != nil {
			return nil, 0, 0, err
		}
		lapsed, err = row.ID, pgx.ErrNoRows
	}
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		row, err = q.InsertMCPChangeSet(ctx, sqlc.InsertMCPChangeSetParams{
			VesselName: in.VesselName, SessionKey: in.SessionKey, OwnerID: owner,
			ServerID: in.ServerID, ServerTitle: in.ServerTitle, McpUrl: in.MCPURL, Sha256: "",
			ExpiresAt: pgtype.Timestamptz{Time: s.now().Add(PendingTTL), Valid: true}, ProposedBy: proposer})
		if err != nil {
			return nil, 0, 0, fmt.Errorf("mcpchanges: create set: %w", err)
		}
	case err != nil:
		return nil, 0, 0, fmt.Errorf("mcpchanges: lock pending set: %w", err)
	}
	calls, err := q.ListMCPChangeCalls(ctx, row.ID)
	if err != nil {
		return nil, 0, 0, err
	}
	seq := len(calls) + 1
	if err := q.InsertMCPChangeCall(ctx, sqlc.InsertMCPChangeCallParams{ChangeSetID: row.ID, Seq: int32(seq),
		Tool: in.Tool, ToolTitle: in.ToolTitle, Arguments: in.Arguments}); err != nil {
		return nil, 0, 0, fmt.Errorf("mcpchanges: add call: %w", err)
	}
	set := fromRow(row)
	set.Calls = append(callsFrom(calls), Call{Seq: seq, Tool: in.Tool, ToolTitle: in.ToolTitle, Arguments: in.Arguments})
	set.CallCount = len(set.Calls)
	set.SHA256 = Hash(set.ServerID, set.Calls)
	if err := q.SetMCPChangeSetHash(ctx, sqlc.SetMCPChangeSetHashParams{ID: row.ID, Sha256: set.SHA256}); err != nil {
		return nil, 0, 0, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, 0, 0, err
	}
	return set, seq, lapsed, nil
}

// Get reads a set and its calls.
func (s *Store) Get(ctx context.Context, id int64) (*Set, error) {
	q := sqlc.New(s.pool)
	row, err := q.GetMCPChangeSet(ctx, id)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	calls, err := q.ListMCPChangeCalls(ctx, id)
	if err != nil {
		return nil, err
	}
	set := fromRow(row)
	set.Calls = callsFrom(calls)
	set.CallCount = len(set.Calls)
	return set, nil
}

// SetSummary attaches the agent's one-line summary to a pending set its own chat holds.
func (s *Store) SetSummary(ctx context.Context, id int64, vessel, sessionKey, summary string) (*Set, error) {
	row, err := sqlc.New(s.pool).SetMCPChangeSetSummary(ctx, sqlc.SetMCPChangeSetSummaryParams{
		ID: id, VesselName: vessel, SessionKey: sessionKey, Summary: summary})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return fromRow(row), nil
}

// Claim moves a pending set to approved when owner decides it and sha matches its calls. It is the
// one transition execution starts from, so a set is sent upstream at most once.
func (s *Store) Claim(ctx context.Context, id int64, owner, sha string) (*Set, error) {
	who := strings.TrimSpace(owner)
	row, err := sqlc.New(s.pool).ApproveMCPChangeSet(ctx,
		sqlc.ApproveMCPChangeSetParams{ID: id, DecidedBy: &who, Sha256: sha})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return s.Get(ctx, row.ID)
}

// Reject declines a pending set on behalf of its owner.
func (s *Store) Reject(ctx context.Context, id int64, owner, reason string) (*Set, error) {
	who := strings.TrimSpace(owner)
	row, err := sqlc.New(s.pool).RejectMCPChangeSet(ctx,
		sqlc.RejectMCPChangeSetParams{ID: id, DecidedBy: &who, RejectReason: reason})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return s.Get(ctx, row.ID)
}

// Withdraw retires a pending set the chat holds before its owner decides it.
func (s *Store) Withdraw(ctx context.Context, id int64, vessel, sessionKey, reason string) (*Set, error) {
	row, err := sqlc.New(s.pool).WithdrawMCPChangeSet(ctx,
		sqlc.WithdrawMCPChangeSetParams{ID: id, VesselName: vessel, SessionKey: sessionKey, RejectReason: reason})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return s.Get(ctx, row.ID)
}

// RecordResult stores what the upstream answered for one call.
func (s *Store) RecordResult(ctx context.Context, id int64, seq int, result string, isError bool) error {
	return sqlc.New(s.pool).RecordMCPChangeCallResult(ctx, sqlc.RecordMCPChangeCallResultParams{
		ChangeSetID: id, Seq: int32(seq), Result: &result, IsError: isError})
}

// Finish ends an approved set as executed or failed.
func (s *Store) Finish(ctx context.Context, id int64, state string) (*Set, error) {
	row, err := sqlc.New(s.pool).FinishMCPChangeSet(ctx, sqlc.FinishMCPChangeSetParams{ID: id, State: state})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return s.Get(ctx, row.ID)
}

// ExpireStale retires every pending set past its expiry.
func (s *Store) ExpireStale(ctx context.Context) ([]*Set, error) {
	rows, err := sqlc.New(s.pool).ExpireMCPChangeSets(ctx)
	return setsFrom(rows), err
}

// FailInterrupted fails approved sets whose execution never finished (a gateway restart mid-send).
// They are never re-sent: a call may already have reached the upstream.
func (s *Store) FailInterrupted(ctx context.Context, approvedBefore time.Time) ([]*Set, error) {
	rows, err := sqlc.New(s.pool).FailInterruptedMCPChangeSets(ctx, pgtype.Timestamptz{Time: approvedBefore, Valid: true})
	return setsFrom(rows), err
}

// PendingForVessels lists the undecided sets of each vessel, without their calls.
func (s *Store) PendingForVessels(ctx context.Context, vessels []string) (map[string][]*Set, error) {
	if len(vessels) == 0 {
		return nil, nil
	}
	rows, err := sqlc.New(s.pool).PendingMCPChangeSetsForVessels(ctx, vessels)
	if err != nil {
		return nil, err
	}
	out := map[string][]*Set{}
	for _, r := range rows {
		out[r.VesselName] = append(out[r.VesselName], pendingSet(sqlc.PendingMCPChangeSetsForOwnerRow(r)))
	}
	return out, nil
}

// PendingForOwner lists the undecided sets waiting on owner.
func (s *Store) PendingForOwner(ctx context.Context, owner string) ([]*Set, error) {
	rows, err := sqlc.New(s.pool).PendingMCPChangeSetsForOwner(ctx, strings.TrimSpace(owner))
	if err != nil {
		return nil, err
	}
	out := make([]*Set, 0, len(rows))
	for _, r := range rows {
		out = append(out, pendingSet(r))
	}
	return out, nil
}

func pendingSet(r sqlc.PendingMCPChangeSetsForOwnerRow) *Set {
	set := fromRow(sqlc.McpChangeSet{
		ID: r.ID, VesselName: r.VesselName, SessionKey: r.SessionKey,
		OwnerID: r.OwnerID, ProposedBy: r.ProposedBy, ServerID: r.ServerID, ServerTitle: r.ServerTitle,
		McpUrl: r.McpUrl, State: r.State, Summary: r.Summary, Sha256: r.Sha256,
		CreatedAt: r.CreatedAt, ExpiresAt: r.ExpiresAt,
	})
	set.CallCount = int(r.CallCount)
	return set
}

func fromRow(r sqlc.McpChangeSet) *Set {
	s := &Set{
		ID: r.ID, VesselName: r.VesselName, SessionKey: r.SessionKey, OwnerID: r.OwnerID,
		ProposedBy: r.ProposedBy, ServerID: r.ServerID, ServerTitle: r.ServerTitle, MCPURL: r.McpUrl,
		State: r.State, Summary: r.Summary, SHA256: r.Sha256, RejectReason: r.RejectReason,
		CreatedAt: r.CreatedAt.Time, ExpiresAt: r.ExpiresAt.Time,
		DecidedAt: timePtr(r.DecidedAt), FinishedAt: timePtr(r.FinishedAt),
	}
	if r.DecidedBy != nil {
		s.DecidedBy = *r.DecidedBy
	}
	return s
}

func setsFrom(rows []sqlc.McpChangeSet) []*Set {
	out := make([]*Set, 0, len(rows))
	for _, r := range rows {
		out = append(out, fromRow(r))
	}
	return out
}

func callsFrom(rows []sqlc.McpChangeCall) []Call {
	out := make([]Call, 0, len(rows))
	for _, c := range rows {
		out = append(out, Call{Seq: int(c.Seq), Tool: c.Tool, ToolTitle: c.ToolTitle, Arguments: c.Arguments,
			Result: c.Result, IsError: c.IsError, ExecutedAt: timePtr(c.ExecutedAt)})
	}
	return out
}

func timePtr(t pgtype.Timestamptz) *time.Time {
	if !t.Valid {
		return nil
	}
	v := t.Time
	return &v
}

// Delegation lets Proposer's sessions propose write calls to the target's ServerID.
type Delegation struct {
	Proposer  string
	ServerID  string
	CreatedAt time.Time
}

// Delegations lists whom target lets propose changes, and to which servers.
func (s *Store) Delegations(ctx context.Context, target string) ([]Delegation, error) {
	rows, err := sqlc.New(s.pool).ListMCPDelegations(ctx, strings.TrimSpace(target))
	if err != nil {
		return nil, err
	}
	out := make([]Delegation, 0, len(rows))
	for _, r := range rows {
		out = append(out, Delegation{Proposer: r.ProposerID, ServerID: r.ServerID, CreatedAt: r.CreatedAt.Time})
	}
	return out, nil
}

// Delegate lets proposer's sessions propose write calls to target's server; adding it twice is a no-op.
func (s *Store) Delegate(ctx context.Context, target, proposer, server string) error {
	return sqlc.New(s.pool).InsertMCPDelegation(ctx, sqlc.InsertMCPDelegationParams{
		TargetID: strings.TrimSpace(target), ProposerID: strings.TrimSpace(proposer), ServerID: server})
}

// Undelegate removes a delegation and returns the ids of the proposals it leaves pending, for the
// caller to reject; ErrNotFound when there was none.
func (s *Store) Undelegate(ctx context.Context, target, proposer, server string) ([]int64, error) {
	target, proposer = strings.TrimSpace(target), strings.TrimSpace(proposer)
	q := sqlc.New(s.pool)
	n, err := q.DeleteMCPDelegation(ctx, sqlc.DeleteMCPDelegationParams{TargetID: target, ProposerID: proposer,
		ServerID: server})
	if err != nil {
		return nil, err
	}
	if n == 0 {
		return nil, ErrNotFound
	}
	return q.PendingMCPProposalIDs(ctx, sqlc.PendingMCPProposalIDsParams{OwnerID: target, ProposedBy: proposer,
		ServerID: server})
}

// Delegated reports whether target lets proposer propose write calls to server.
func (s *Store) Delegated(ctx context.Context, target, proposer, server string) (bool, error) {
	return sqlc.New(s.pool).HasMCPDelegation(ctx, sqlc.HasMCPDelegationParams{
		TargetID: strings.TrimSpace(target), ProposerID: strings.TrimSpace(proposer), ServerID: server})
}

// OtherPendingProposals counts proposer's undecided sets for target, besides the one in's chat would join.
func (s *Store) OtherPendingProposals(ctx context.Context, in Hold) (int, error) {
	n, err := sqlc.New(s.pool).CountOtherPendingMCPProposals(ctx, sqlc.CountOtherPendingMCPProposalsParams{
		OwnerID: strings.TrimSpace(in.OwnerID), ProposedBy: strings.TrimSpace(in.ProposedBy),
		VesselName: in.VesselName, SessionKey: in.SessionKey, ServerID: in.ServerID})
	return int(n), err
}

// Title is the server's label, or its id.
func (s *Set) Title() string {
	if strings.TrimSpace(s.ServerTitle) != "" {
		return s.ServerTitle
	}
	return s.ServerID
}

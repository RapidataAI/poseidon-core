package writerunsapi

import (
	"context"
	"errors"
	"time"

	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
	"github.com/RapidataAI/poseidon-core/pkg/runspec"
)

// RunsServiceName is what the write-runs module offers its Runs under.
const RunsServiceName = ModuleID + ".runs"

// OfferRuns publishes the write-runs module's Runs, from its Provision.
func OfferRuns(services moduleapi.ServicePoint, r Runs) { runsService.Offer(services, r) }

var runsService = moduleapi.ServiceKey[Runs]{Name: RunsServiceName}

// UseRuns returns the write-runs module's Runs from services; ok is false while write-runs is off.
func UseRuns(services moduleapi.ServicePoint) (Runs, bool) { return runsService.Use(services) }

// ErrRunNotFound is Get's answer for an id that names no run.
var ErrRunNotFound = errors.New("writerunsapi: run not found")

// Runs reads write runs and decides them for a person a module has identified, under the same checks
// as the dashboard: the run approval policy, author-or-admin, the approval hash and maintenance.
type Runs interface {
	Get(ctx context.Context, id int64) (RunView, error)
	// List leaves RunView.Script and Args empty.
	List(ctx context.Context, f RunFilter) ([]RunView, error)
	// Approve grants the default budget. With startNow, a start that fails after the grant
	// returns the approved run and the start's error together.
	Approve(ctx context.Context, id int64, approver moduleapi.Person, approvalHash string, startNow bool) (RunView, error)
	Reject(ctx context.Context, id int64, approver moduleapi.Person, reason string) (RunView, error)
	// OnTransition registers in Provision under the caller's module ID (later panics; a failed module's is dropped).
	// It hears every status from proposed on, on its own goroutine on the committing replica: compare At to order.
	OnTransition(moduleID string, fn func(ctx context.Context, t RunTransition))
	// Gate registers like OnTransition, except a failed module's gate refuses every run, so call it first in Provision.
	// Asked before every approval and start, it can only refuse; an error, a panic or 10s silent is 403 "gate".
	Gate(moduleID string, fn RunGate)
}

// RunGate refuses actor's approval or start of run with an error the person is shown.
type RunGate func(ctx context.Context, run RunView, actor moduleapi.Person, phase GatePhase) error

// GatePhase is the decision a RunGate is asked about; "Approve & run" asks both.
type GatePhase string

// The phases a gate is asked in.
const (
	GateApprove GatePhase = "approve"
	GateStart   GatePhase = "start"
)

// RunFilter narrows List; zero fields match every run. Before pages: pass the last page's lowest ID.
type RunFilter struct {
	Vessel string
	Status string
	Before int64
	// Limit is capped at 200.
	Limit int
}

// RunView is one run as another module reads it.
type RunView struct {
	ID          int64
	Vessel      string
	SessionKey  string
	AuthorID    string
	AuthorEmail string
	Slug        string
	Intent      string
	BlastRadius string
	Script      string
	Args        []string
	// ApprovalHash is runspec.ApprovalHash over Script, Args and AccessGrants: what an approval binds.
	ApprovalHash string
	// Capabilities are the granted set once approved, the proposed set before.
	Capabilities   []string
	AccessGrants   []runspec.AccessGrant
	Status         string
	ApproverID     string
	ApproverEmail  string
	RejectReason   string
	MaxRuns        int
	RunsUsed       int
	CreatedAt      time.Time
	ApprovedAt     *time.Time
	GrantExpiresAt *time.Time
	StartedAt      *time.Time
	FinishedAt     *time.Time
	ExitCode       *int
}

// RunTransition is one committed change of a run's status (runspec.Status*).
type RunTransition struct {
	ID           int64
	Status       string
	ApprovalHash string
	AuthorID     string
	ApproverID   string
	Vessel       string
	Capabilities []string
	At           time.Time
	// ExitCode is set once the run finished.
	ExitCode *int
}

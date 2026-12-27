package splits

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"

	"github.com/jackc/pgx/v5"

	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
	"github.com/RapidataAI/poseidon-core/pkg/vesselspec"
)

// The labels a split's vessels carry as poseidon.codes/source.
const (
	sourceChild    = "spawn"
	sourceDetached = "spawn-detached"
)

// codeInternal is the HTTPError.Code every server-side failure in this package
// reports; each one carries its own message.
const codeInternal = "internal"

// Decider approves or rejects a vessel's pending split: on approve it spawns the (possibly
// edited) subtasks as child vessels with their own chats and returns the proposer to
// building. The dashboard's session verb and an auto-approved split both drive it.
type Decider struct {
	store   *Store
	spawner moduleapi.Spawner
	agents  moduleapi.AgentPoint
	work    moduleapi.WorkPoint
	authz   moduleapi.Authz
	chats   moduleapi.ChatPoint
	vessel  func(ctx context.Context, name string) (*poseidonv1alpha1.Vessel, error)
}

// Decision is what a human decided about a node's parked decomposition.
type Decision struct {
	// Action is "approve" or "reject".
	Action string
	// Edited, when non-empty on approve, replaces the proposal
	// (drop/reword/merge/re-model before spawning).
	Edited []ProposedSubtask
	// Model re-pins every approved subtask to one model — the dashboard's
	// decomposition model picker, which sets the whole split at once rather than
	// making the human re-send the subtask list to change one field. Empty leaves
	// each subtask's own choice (or its inheritance) alone, so a caller that
	// doesn't know about the picker can't accidentally reset it.
	Model string
	// Provider re-points the whole split at another model backend, so a human can
	// run a split on another backend than its conductor's.
	// Empty inherits the node's own backend. It is decision-wide for the same
	// reason Model is, and only a human ever sets it.
	Provider string
	// Harness re-points the whole split at another agent binary, any harness a
	// module declares. Empty inherits the node's own. Like Model and
	// Provider it is the blunt instrument — the dashboard sets the three
	// PER SUBTASK through Edited instead, because a split's children are
	// different jobs and the cheap one does not need the expensive agent.
	Harness string
	// Effort re-pins how hard every approved child thinks per turn. Empty leaves
	// each subtask's own level (or its inheritance) alone.
	Effort string
	// Auto approves inside /agent/spawn on the owner's behalf: the decision counts
	// against the feature's budget, and the caller's response replaces the turn.
	Auto bool
	// Grant lets the feature auto-approve this many more children after this split.
	// Only a human sets it.
	Grant int
}

func (dec Decision) grantValid() bool {
	return dec.Grant == 0 || (dec.Grant > 0 && !dec.Auto && dec.Action == "approve")
}

// Decide approves or rejects the pending decomposition on the node named name,
// attributing the decision to deciderID (a users.id). Only the owner approves, and only with
// CanGraduate — it books compute — while any collaborator may reject, which only clears the proposal. On
// approve it returns the spawned child vessel names; any failure comes back as an
// *Error with the HTTP shape to surface.
func (d *Decider) Decide(
	ctx context.Context, name, deciderID string, dec Decision,
) ([]string, *moduleapi.HTTPError) {
	action := dec.Action
	if !dec.grantValid() {
		return nil, &moduleapi.HTTPError{Status: http.StatusBadRequest, Code: "bad_grant",
			Message: "autoGrant must not be negative and goes only with a human approval"}
	}
	parent, err := d.vessel(ctx, name)
	if err != nil {
		return nil, &moduleapi.HTTPError{
			Status: http.StatusInternalServerError, Code: codeInternal, Message: "failed to get session",
		}
	}
	if parent == nil {
		return nil, &moduleapi.HTTPError{Status: http.StatusNotFound, Code: "not_found", Message: "session not found"}
	}
	pending, err := d.store.HasPending(ctx, name)
	if err != nil {
		return nil, &moduleapi.HTTPError{
			Status: http.StatusInternalServerError, Code: codeInternal, Message: "failed to read proposal",
		}
	}
	if !pending {
		return nil, &moduleapi.HTTPError{
			Status: http.StatusConflict, Code: "no_proposal",
			Message: "this node has no decomposition awaiting approval",
		}
	}

	switch action {
	case "reject":
		if err := d.store.Decide(ctx, name, false, false, deciderID, 0); err != nil {
			slog.WarnContext(ctx, "decomposition: record proposal rejection failed", "vessel", name, "error", err)
		}
		if err := d.work.SetState(ctx, name, string(moduleapi.WorkBuilding), true); err != nil {
			return nil, &moduleapi.HTTPError{
				Status: http.StatusInternalServerError, Code: codeInternal, Message: "failed to reject proposal",
			}
		}
		slog.InfoContext(ctx, "decomposition rejected", "vessel", name)
		d.notifyRejected(ctx, name)
		return nil, nil
	case "approve":
		// handled below
	default:
		return nil, &moduleapi.HTTPError{
			Status: http.StatusBadRequest, Code: "bad_action", Message: `action must be "approve" or "reject"`,
		}
	}

	// A collaborator's approval would start vessels shared with nobody but the owner, on the owner's credentials.
	if !dec.Auto && deciderID != parent.Spec.OwnerID {
		return nil, &moduleapi.HTTPError{
			Status: http.StatusForbidden, Code: "not_owner",
			Message: "only the session's owner can approve its decomposition",
		}
	}
	if !d.authz.Can(ctx, deciderID, moduleapi.CapLaunchWork) {
		return nil, &moduleapi.HTTPError{
			Status: http.StatusForbidden, Code: "forbidden",
			Message: "your account is not permitted to approve a decomposition",
		}
	}

	approved, derr := d.approvedSet(ctx, name, dec.Edited)
	if derr != nil {
		return nil, derr
	}
	if len(approved) == 0 {
		return nil, &moduleapi.HTTPError{
			Status: http.StatusBadRequest, Code: "empty_approval",
			Message: "the approved set is empty; reject instead",
		}
	}
	if h := strings.TrimSpace(dec.Harness); h != "" {
		if se := d.agents.Check(moduleapi.AgentSelection{Harness: h}); se != nil {
			return nil, &moduleapi.HTTPError{Status: se.Status, Code: "bad_harness", Message: se.Message}
		}
	}
	if derr := applyPins(approved, dec, parent.Spec.Provider); derr != nil {
		return nil, derr
	}
	for i := range approved {
		approved[i].AutoApproved = dec.Auto
	}

	// Validate the whole set before spawning any of it. A triple that cannot boot
	// (a model its harness cannot run, a child with no key for its backend)
	// used to surface as a spawn failure mid-loop, which leaves the human with
	// half a split, no proposal to retry, and the rest of the work lost.
	for _, sub := range approved {
		if _, err := d.spawner.Prepare(ctx, spawnRequest(name, sub)); err != nil {
			return nil, &moduleapi.HTTPError{Status: http.StatusBadRequest, Code: "bad_subtask",
				Message: fmt.Sprintf("%q cannot spawn: %s", sub.Goal, refusal(err))}
		}
	}
	if dec.Auto {
		if err := d.store.MarkAuto(ctx, name); err != nil {
			return nil, &moduleapi.HTTPError{
				Status: http.StatusInternalServerError, Code: codeInternal, Message: "failed to record proposal",
			}
		}
	}

	// Spawn the nodes. A detached subtask spawns as a root of its own, whose chat is
	// top-level: nesting it under the proposer would read as a child it is not.
	spawned := make([]string, 0, len(approved))
	children := make([]spawnedChild, 0, len(approved))
	for _, sub := range approved {
		place := func(ctx context.Context, tx pgx.Tx, sp moduleapi.Spawned) error {
			return d.store.Place(ctx, tx, name, sp.VesselName, Subtask{Repo: sub.Repo, Goal: sub.Goal,
				SeedPrompt: sub.SeedPrompt, Model: sub.Model, Effort: string(sub.Effort), Machine: sub.Machine,
				Detached: sub.Detached})
		}
		child, err := d.spawner.Spawn(ctx, spawnRequest(name, sub), place)
		if err != nil {
			slog.ErrorContext(ctx, "decomposition: spawn failed", "parent", name, "goal", sub.Goal,
				"detached", sub.Detached, "error", err)
			return spawned, &moduleapi.HTTPError{Status: http.StatusInternalServerError, Code: "spawn_failed",
				Message: fmt.Sprintf("spawned %d/%d before failing: %v", len(spawned), len(approved), err)}
		}
		spawned = append(spawned, child.VesselName)
		children = append(children, spawnedChild{name: child.VesselName, subtask: sub})
	}

	// Mark the proposal approved and return the parent to building — it's now a
	// conductor mid-flight, or (for an all-detached split) back to its own work
	// with nothing delegated. The spawned nodes were already mirrored as they
	// spawned.
	decider := deciderID
	if dec.Auto {
		decider = ""
	}
	if err := d.store.Decide(ctx, name, true, dec.Auto, decider, dec.Grant); err != nil {
		slog.WarnContext(ctx, "decomposition: record proposal approval failed", "vessel", name, "error", err)
	}
	if err := d.work.SetState(ctx, name, string(moduleapi.WorkBuilding), true); err != nil {
		slog.WarnContext(ctx, "decomposition: set work-state after spawn failed", "vessel", name, "error", err)
	}

	slog.InfoContext(ctx, "decomposition approved", "vessel", name, "children", len(spawned), "auto", dec.Auto)
	if dec.Auto {
		return spawned, nil
	}
	// Acknowledge last, so the node's own turn sees the settled world: children
	// spawned, proposal decided, work-state back to building.
	d.notifyApproved(ctx, name, children)
	return spawned, nil
}

// approvedSet is the set an approval spawns: the caller's edited list if provided, else the
// proposal verbatim.
func (d *Decider) approvedSet(ctx context.Context, name string, edited []ProposedSubtask,
) ([]ProposedSubtask, *moduleapi.HTTPError) {
	approved := make([]ProposedSubtask, 0)
	if len(edited) > 0 {
		for _, s := range edited {
			goal := strings.TrimSpace(s.Goal)
			if goal == "" {
				continue
			}
			approved = append(approved, ProposedSubtask{
				Repo: strings.TrimSpace(s.Repo), Goal: goal, SeedPrompt: strings.TrimSpace(s.SeedPrompt),
				Model: strings.TrimSpace(s.Model), Provider: s.Provider, Harness: s.Harness,
				Effort: s.Effort, Machine: strings.TrimSpace(s.Machine), Detached: s.Detached,
			})
		}
		if len(approved) > maxProposedSubtasks {
			return nil, &moduleapi.HTTPError{
				Status: http.StatusBadRequest, Code: "too_many_subtasks",
				Message: fmt.Sprintf("too many subtasks (%d); max %d per decomposition", len(approved), maxProposedSubtasks),
			}
		}
		return approved, nil
	}
	stored, err := d.store.Pending(ctx, []string{name})
	if err != nil || stored[name] == nil {
		return nil, &moduleapi.HTTPError{
			Status: http.StatusInternalServerError, Code: codeInternal, Message: "failed to read proposal",
		}
	}
	for _, s := range stored[name].Subtasks {
		effort, err := vesselspec.ParseEffort(s.Effort)
		if err != nil {
			return nil, &moduleapi.HTTPError{
				Status: http.StatusInternalServerError, Code: codeInternal, Message: "failed to read proposal",
			}
		}
		approved = append(approved, ProposedSubtask{
			Repo: s.Repo, Goal: s.Goal, SeedPrompt: s.SeedPrompt, Model: s.Model,
			Effort: effort, Machine: s.Machine, Detached: s.Detached,
		})
	}
	return approved, nil
}

// applyPins folds the decision-wide harness, model, provider and effort onto
// every approved subtask, in place. All four win over whatever each carried:
// the human deciding is later — and more authoritative — than the agent that
// proposed, and than a per-subtask pick this same decision sent.
//
// A decision that sets a per-subtask agent sends no
// decision-wide pin at all, so the two can't fight. An omitted model resolves at
// spawn time — a child that lands on a different agent than its parent takes
// that agent's default rather than inheriting an id its backend never heard of
// (vessel.ResolveChildAgent) — which is what makes `--provider <id>` a complete
// instruction on its own. Choosing the backend the node already runs on is not a
// switch and leaves each subtask's own model (or its inheritance) alone.
func applyPins(approved []ProposedSubtask, dec Decision,
	parentProvider poseidonv1alpha1.VesselProvider,
) *moduleapi.HTTPError {
	if h := strings.TrimSpace(dec.Harness); h != "" {
		harness, err := vesselspec.ParseHarness(h)
		if err != nil {
			return &moduleapi.HTTPError{Status: http.StatusBadRequest, Code: "bad_harness", Message: err.Error()}
		}
		for i := range approved {
			approved[i].Harness = harness
		}
	}
	if e := strings.TrimSpace(dec.Effort); e != "" {
		effort, err := vesselspec.ParseEffort(e)
		if err != nil {
			return &moduleapi.HTTPError{Status: http.StatusBadRequest, Code: "bad_effort", Message: err.Error()}
		}
		for i := range approved {
			approved[i].Effort = effort
		}
	}
	model := strings.TrimSpace(dec.Model)
	if model != "" {
		for i := range approved {
			approved[i].Model = model
		}
	}
	if strings.TrimSpace(dec.Provider) == "" {
		return nil
	}
	provider, err := vesselspec.ParseProvider(dec.Provider)
	if err != nil {
		return &moduleapi.HTTPError{Status: http.StatusBadRequest, Code: "bad_provider", Message: err.Error()}
	}
	// Normalize the parent's side too: a CR predating the field stores "" for
	// the native provider, and comparing raw would read a no-op pick as a switch and flatten
	// every subtask's model to the backend default.
	current, _ := vesselspec.ParseProvider(string(parentProvider))
	if provider == current {
		return nil
	}
	for i := range approved {
		approved[i].Provider = provider
		if model == "" {
			approved[i].Model = ""
		}
	}
	return nil
}

// spawnRequest is the spawn of one approved subtask of proposer's split: a node- child
// nested under the proposer's chat, or a detached session- root at the top level.
func spawnRequest(proposer string, sub ProposedSubtask) moduleapi.SpawnRequest {
	boot := strings.TrimSpace(sub.BootPrompt())
	req := moduleapi.SpawnRequest{
		Prompt: boot, Title: sub.Goal, Source: sourceChild,
		Model: sub.Model, Provider: string(sub.Provider), Harness: string(sub.Harness), Effort: string(sub.Effort),
		Machine: sub.Machine,
		From:    &moduleapi.SpawnFrom{Vessel: proposer},
		Tracked: &moduleapi.SpawnTracked{},
		Chat:    &moduleapi.SpawnChat{ParentVessel: proposer, Seed: boot},
	}
	if sub.Detached {
		req.Source, req.Chat.ParentVessel = sourceDetached, ""
	}
	return req
}

// refusal is what a spawn's refusal tells the approver.
func refusal(err error) string {
	if se, ok := errors.AsType[*moduleapi.SpawnError](err); ok {
		return se.Message
	}
	return err.Error()
}

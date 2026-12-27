package splits

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strings"

	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"
	"github.com/RapidataAI/poseidon-core/pkg/machineprofile"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
	"github.com/RapidataAI/poseidon-core/pkg/vesselspec"
)

// maxProposedSubtasks caps a single decomposition proposal. The human still
// approves each set; this just keeps one ask reviewable.
const maxProposedSubtasks = 12

// maxSplitBodyBytes bounds JSON request bodies on split and message endpoints.
const maxSplitBodyBytes = 1 << 20

// SpawnHandler accepts a decomposition proposal from a node. A split inside the
// tree's auto-approval budget (AutoApproveRefusal) spawns at once through
// the same decider a human drives; any other is parked until a human approves
// (which spawns the children) or rejects it via the dashboard.
//
// The parent/feature lineage is derived server-side from the authenticated
// caller — the agent cannot forge where its children attach. A subtask marked
// `detached` attaches nowhere at all: it becomes its own feature root, for work
// the caller found but was not asked to do.
type SpawnHandler struct {
	store   *Store
	work    moduleapi.WorkPoint
	live    func(ctx context.Context) ([]moduleapi.LiveVessel, error)
	vessel  func(ctx context.Context, name string) (*poseidonv1alpha1.Vessel, error)
	decider *Decider
	// machines are the machine profiles a child may name; the zero value admits only standard.
	machines machineprofile.Set
}

// SpawnRequest is the JSON body: the subtasks the caller wants to break into.
type SpawnRequest struct {
	Subtasks []struct {
		Repo       string `json:"repo"`
		Goal       string `json:"goal"`
		SeedPrompt string `json:"seedPrompt"`
		// Model pins this one child to a model. Omit to inherit the caller's,
		// which is what a conductor almost always wants — set it only to move a
		// deliberately cheap or deliberately hard leaf off the parent's model.
		// Never validated against a known list, matching Spec.Model's policy.
		Model string `json:"model"`
		// Effort pins how hard this one child thinks per turn (low … ultracode).
		// Omit to inherit the caller's. Unlike the backend, this is ours to propose.
		Effort string `json:"effort"`
		// Machine runs this one child on a machine profile, e.g. highmem. Omit for
		// standard; it is never inherited, and a non-standard one needs a human.
		Machine string `json:"machine"`
		// Detached spawns this subtask as its own feature root instead of a child
		// of the caller: nothing about it reports back. For work the caller tripped
		// over but was not asked to do.
		Detached bool `json:"detached"`
	} `json:"subtasks"`
}

// SpawnResponse confirms the proposal was parked, or names the children an
// auto-approval spawned.
type SpawnResponse struct {
	Status     string `json:"status"` // "awaiting-approval" | "auto-approved"
	FeatureRef string `json:"featureRef"`
	Count      int    `json:"count"`
	// Detached is how many of Count would spawn as their own feature root rather
	// than as children, echoed back so the caller can see the flag landed — it is
	// the difference between work that reports to it and work that doesn't.
	Detached int  `json:"detached,omitempty"`
	MaxNodes int  `json:"maxNodes"`
	MaxDepth int  `json:"maxDepth"`
	Replaced bool `json:"replaced,omitempty"` // true when this proposal superseded a prior pending one
	// Gated is why a parked split needed a human rather than spawning on its own.
	Gated   string        `json:"gated,omitempty"`
	Spawned []SpawnedNode `json:"spawned,omitempty"`
}

// SpawnedNode is one child an auto-approval started; Name is its /agent/message target.
type SpawnedNode struct {
	Name string `json:"name"`
	Repo string `json:"repo,omitempty"`
	Goal string `json:"goal"`
}

func (h *SpawnHandler) HandleSpawn(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	viewer, _ := moduleapi.ViewerFromContext(r.Context())
	caller, err := h.vessel(r.Context(), viewer.Vessel)
	if err != nil || caller == nil {
		http.Error(w, "unauthenticated", http.StatusUnauthorized)
		return
	}

	var req SpawnRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxSplitBodyBytes)).Decode(&req); err != nil {
		if _, tooBig := errors.AsType[*http.MaxBytesError](err); tooBig {
			http.Error(w, "request body too large", http.StatusRequestEntityTooLarge)
			return
		}
		http.Error(w, "invalid JSON body", http.StatusBadRequest)
		return
	}

	subtasks, children, err := h.parseProposedSubtasks(req)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}

	ctx := r.Context()
	// Parking a split is board work, so it makes the caller tracked work. A vessel a conversation
	// check claims stays a conversation, yet still conducts children: lineage lives here, not on its card.
	if _, err := h.work.Track(ctx, caller.Name); err != nil {
		slog.WarnContext(ctx, "spawn: tracked check failed", "vessel", caller.Name, "err", err)
		http.Error(w, "failed to record proposal", http.StatusInternalServerError)
		return
	}

	// Both structural backstops bound the caller's *tree*, so they count only the
	// subtasks that would join it. A detached subtask starts a feature of its own
	// at depth 0 and belongs to no existing one, so charging it against this tree's
	// depth or node budget would refuse a spawn that adds nothing to either — and
	// a node deep in a tall tree is exactly where unrelated work gets noticed.
	featureRef, depth, err := h.store.Root(ctx, caller.Name)
	if err != nil {
		slog.WarnContext(ctx, "spawn: reading the caller's place in its tree failed", "vessel", caller.Name, "err", err)
		http.Error(w, "failed to evaluate feature budget", http.StatusInternalServerError)
		return
	}
	autoSpawned, granted := 0, 0
	var autoErr error
	if children > 0 {
		// Backstop: depth. Children would sit one level below the caller.
		if depth+1 > MaxFeatureDepth {
			http.Error(w, fmt.Sprintf("decomposition would exceed the max tree depth of %d", MaxFeatureDepth),
				http.StatusUnprocessableEntity)
			return
		}

		// Backstop: per-feature node count, of the tree's vessels still alive.
		existing, err := h.liveMembers(ctx, featureRef)
		if err != nil {
			slog.WarnContext(ctx, "spawn: feature member count failed", "feature", featureRef, "err", err)
			http.Error(w, "failed to evaluate feature budget", http.StatusInternalServerError)
			return
		}
		if existing+children > MaxFeatureNodes {
			http.Error(w, fmt.Sprintf("decomposition would exceed the per-feature node cap of %d (currently %d)",
				MaxFeatureNodes, existing), http.StatusUnprocessableEntity)
			return
		}
		if b, err := h.store.Budget(ctx, featureRef); err != nil {
			autoErr = err
		} else {
			autoSpawned, granted = b.Spawned, b.Granted
		}
	}

	// Record the proposal; a fresh one supersedes the caller's pending split in place, so a
	// parked plan can be revised without a reject and re-POST round-trip. The caller stays
	// building: the pending proposal itself is what asks a human.
	stored := make([]Subtask, 0, len(subtasks))
	for _, s := range subtasks {
		stored = append(stored, Subtask{Repo: s.Repo, Goal: s.Goal, SeedPrompt: s.SeedPrompt, Model: s.Model,
			Effort: string(s.Effort), Machine: s.Machine, Detached: s.Detached})
	}
	replaced, err := h.store.Record(ctx, caller.Name, stored)
	if err != nil {
		slog.WarnContext(ctx, "spawn: recording the proposal failed", "vessel", caller.Name, "err", err)
		http.Error(w, "failed to record proposal", http.StatusInternalServerError)
		return
	}

	gated := "auto-approval is not available in this deployment"
	switch {
	case viewer.SharedPolicy.Shared():
		gated = "splits from a shared session require the owner's approval"
	case h.decider == nil:
	case autoErr != nil:
		slog.WarnContext(ctx, "spawn: auto-approval budget read failed", "feature", featureRef, "err", autoErr)
		gated = "the feature's auto-approval budget could not be read"
	default:
		gated = AutoApproveRefusal(caller, subtasks, depth, autoSpawned, granted)
	}
	if gated == "" {
		spawned, derr := h.decider.Decide(ctx, caller.Name, caller.Spec.OwnerID, Decision{Action: "approve", Auto: true})
		if derr == nil {
			slog.InfoContext(ctx, "spawn: auto-approved decomposition",
				"vessel", caller.Name, "feature", featureRef, "children", len(spawned))
			nodes := make([]SpawnedNode, 0, len(spawned))
			for i, name := range spawned {
				nodes = append(nodes, SpawnedNode{Name: name, Repo: subtasks[i].Repo, Goal: subtasks[i].Goal})
			}
			writeSpawnResponse(w, SpawnResponse{
				Status: "auto-approved", FeatureRef: featureRef, Count: len(subtasks), Spawned: nodes,
				MaxNodes: MaxFeatureNodes, MaxDepth: MaxFeatureDepth, Replaced: replaced,
			})
			return
		}
		// A split that spawned part of itself is past parking; the rest is an error.
		if len(spawned) > 0 {
			http.Error(w, derr.Message, derr.Status)
			return
		}
		slog.InfoContext(ctx, "spawn: auto-approval declined, parking for a human",
			"vessel", caller.Name, "code", derr.Code, "err", derr.Message)
		gated = derr.Message
	}

	slog.InfoContext(ctx, "spawn: parked decomposition for approval",
		"vessel", caller.Name, "feature", featureRef, "subtasks", len(subtasks),
		"detached", len(subtasks)-children, "replaced", replaced, "gated", gated)
	writeSpawnResponse(w, SpawnResponse{
		Status:     "awaiting-approval",
		FeatureRef: featureRef,
		Count:      len(subtasks),
		Detached:   len(subtasks) - children,
		Gated:      gated,
		MaxNodes:   MaxFeatureNodes,
		MaxDepth:   MaxFeatureDepth,
		Replaced:   replaced,
	})
}

// liveMembers counts root's tree, root included, among the vessels still alive.
func (h *SpawnHandler) liveMembers(ctx context.Context, root string) (int, error) {
	tree, err := h.store.Tree(ctx, root)
	if err != nil {
		return 0, err
	}
	live, err := h.live(ctx)
	if err != nil {
		return 0, err
	}
	n := 0
	for _, lv := range live {
		if slices.Contains(tree, lv.Name) {
			n++
		}
	}
	return max(n, 1), nil
}

func (h *SpawnHandler) parseProposedSubtasks(
	req SpawnRequest,
) ([]ProposedSubtask, int, error) {
	subtasks := make([]ProposedSubtask, 0, len(req.Subtasks))
	children := 0
	for _, s := range req.Subtasks {
		goal := strings.TrimSpace(s.Goal)
		if goal == "" {
			continue
		}
		effort, err := vesselspec.ParseEffort(s.Effort)
		if err != nil {
			return nil, 0, err
		}
		machine := machineprofile.Normalize(s.Machine)
		if !h.machines.Known(machine) {
			return nil, 0, fmt.Errorf("unknown or disabled machine %q", s.Machine)
		}
		if machineprofile.IsStandard(machine) {
			machine = ""
		}
		if !s.Detached {
			children++
		}
		subtasks = append(subtasks, ProposedSubtask{
			Repo:       strings.TrimSpace(s.Repo),
			Goal:       goal,
			SeedPrompt: strings.TrimSpace(s.SeedPrompt),
			Model:      strings.TrimSpace(s.Model),
			Effort:     effort,
			Machine:    machine,
			Detached:   s.Detached,
		})
	}
	if len(subtasks) == 0 {
		return nil, 0, fmt.Errorf("at least one subtask with a non-empty goal is required")
	}
	if len(subtasks) > maxProposedSubtasks {
		return nil, 0, fmt.Errorf("too many subtasks (%d); max %d per proposal", len(subtasks), maxProposedSubtasks)
	}
	return subtasks, children, nil
}

func writeSpawnResponse(w http.ResponseWriter, resp SpawnResponse) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(resp)
}

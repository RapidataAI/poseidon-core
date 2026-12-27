package splits

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
	"github.com/RapidataAI/poseidon-core/pkg/vesselspec"
)

// decompositionRequest is the body for POST /api/sessions/{id}/decomposition.
// action is "approve" or "reject". On approve, an optional edited subtasks list
// replaces the proposal (drop/reword/merge before spawning); omitting it
// approves the proposal verbatim.
type decompositionRequest struct {
	Action   string `json:"action"`
	Subtasks []struct {
		Repo       string `json:"repo"`
		Goal       string `json:"goal"`
		SeedPrompt string `json:"seedPrompt"`
		// Model / Provider / Harness are this ONE child's agent — the approval
		// card carries a picker per row, because a split's subtasks are different
		// jobs and the cheap one does not need the expensive agent. Each is
		// omitted to inherit the deciding node's. They travel together: a model id
		// belongs to exactly one backend, and two of the three harnesses serve
		// exactly one backend each.
		Model    string `json:"model"`
		Provider string `json:"provider,omitempty"`
		Harness  string `json:"harness,omitempty"`
		// Effort is this ONE child's reasoning level, on the same per-row picker;
		// omitted inherits the deciding node's.
		Effort string `json:"effort,omitempty"`
		// Machine is this ONE child's machine profile; omitted is standard.
		Machine string `json:"machine,omitempty"`
		// Detached spawns this entry as its own feature root rather than a child
		// of the node being approved (vessel.SpawnRoot).
		Detached bool `json:"detached"`
	} `json:"subtasks,omitempty"`
	// Model / Provider / Harness / Effort at the top level re-pin EVERY approved
	// child at once, overriding the per-subtask fields above. Omitted/empty
	// inherits this node's.
	Model    string `json:"model,omitempty"`
	Provider string `json:"provider,omitempty"`
	Harness  string `json:"harness,omitempty"`
	Effort   string `json:"effort,omitempty"`
	// AutoGrant lets the feature auto-approve this many more children after this split.
	AutoGrant int `json:"autoGrant,omitempty"`
}

// handleDecomposition approves or rejects a node's pending decomposition from
// the dashboard (POST /api/sessions/{id}/decomposition). It decodes the body,
// attributes the decision to the signed-in user, and renders the shared
// Decider's outcome.
func (d *Decider) handleDecomposition(w http.ResponseWriter, r *http.Request, name string) {
	ctx := r.Context()
	var req decompositionRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxSplitBodyBytes)).Decode(&req); err != nil {
		if _, tooBig := errors.AsType[*http.MaxBytesError](err); tooBig {
			moduleapi.WriteError(w, http.StatusRequestEntityTooLarge, "too_large", "request body too large")
			return
		}
		moduleapi.WriteError(w, http.StatusBadRequest, "bad_request", "invalid JSON body")
		return
	}

	if req.AutoGrant > MaxAutoGrant {
		moduleapi.WriteError(w, http.StatusBadRequest, "bad_grant", fmt.Sprintf("autoGrant may be at most %d", MaxAutoGrant))
		return
	}

	viewer, _ := moduleapi.ViewerFromContext(ctx)
	deciderID := viewer.UserID
	edited := make([]ProposedSubtask, 0, len(req.Subtasks))
	for _, s := range req.Subtasks {
		harness, err := vesselspec.ParseHarness(s.Harness)
		if err != nil {
			moduleapi.WriteError(w, http.StatusBadRequest, "invalid_harness", err.Error())
			return
		}
		if harness != "" {
			if se := d.agents.Check(moduleapi.AgentSelection{Harness: string(harness)}); se != nil {
				moduleapi.WriteError(w, se.Status, se.Code, se.Message)
				return
			}
		}
		provider, err := vesselspec.ParseProvider(s.Provider)
		if err != nil {
			moduleapi.WriteError(w, http.StatusBadRequest, "invalid_provider", err.Error())
			return
		}
		effort, err := vesselspec.ParseEffort(s.Effort)
		if err != nil {
			moduleapi.WriteError(w, http.StatusBadRequest, "invalid_effort", err.Error())
			return
		}
		// An unsent provider must stay unset: ParseProvider spells the empty value out as the
		// default, which would pin every child to the native provider instead of letting it inherit the node's agent.
		if strings.TrimSpace(s.Provider) == "" {
			provider = ""
		}
		edited = append(edited, ProposedSubtask{
			Repo: s.Repo, Goal: s.Goal, SeedPrompt: s.SeedPrompt, Model: s.Model,
			Provider: provider, Harness: harness, Effort: effort, Machine: s.Machine, Detached: s.Detached,
		})
	}

	spawned, derr := d.Decide(ctx, name, deciderID, Decision{
		Action: req.Action, Edited: edited,
		Model: req.Model, Provider: req.Provider, Harness: req.Harness, Effort: req.Effort,
		Grant: req.AutoGrant,
	})
	if derr != nil {
		moduleapi.WriteHTTPError(w, derr)
		return
	}
	if req.Action == "reject" {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusCreated)
	json.NewEncoder(w).Encode(map[string]any{"spawned": spawned})
}

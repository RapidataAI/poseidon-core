package splits

import (
	"fmt"
	"slices"

	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"
	"github.com/RapidataAI/poseidon-core/pkg/machineprofile"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
	"github.com/RapidataAI/poseidon-core/pkg/vesselspec"
)

// Structural backstops. The human approval gate is the real ceiling; these guard against
// a runaway tree even so.
const (
	MaxFeatureDepth = 6
	MaxFeatureNodes = 50
)

// A split spawns without a human while its children sit no deeper than
// AutoApproveMaxDepth and the feature holds at most AutoApproveMaxNodes auto-spawned
// vessels plus whatever humans granted it, never more than MaxAutoGrant at one approval.
const (
	AutoApproveMaxDepth = 3
	AutoApproveMaxNodes = 5
	MaxAutoGrant        = MaxFeatureNodes
)

// AutoApproveRefusal says why a split must wait for a human, or "" when it may spawn
// on its own. Unattended, a child may not outrank its parent's model or effort.
func AutoApproveRefusal(parent *poseidonv1alpha1.Vessel, subs []ProposedSubtask,
	depth, autoSpawned, granted int,
) string {
	if depth+1 > AutoApproveMaxDepth {
		return fmt.Sprintf("children would sit at depth %d, past the auto-approval depth of %d", depth+1, AutoApproveMaxDepth)
	}
	if limit := AutoApproveMaxNodes + granted; autoSpawned+len(subs) > limit {
		return fmt.Sprintf("the feature has auto-spawned %d of %d vessels; %d more needs a human",
			autoSpawned, limit, len(subs))
	}
	parentModel, parentEffort := parent.ChatModel(parent.Spec.Chat), parent.ChatEffort(parent.Spec.Chat)
	for _, s := range subs {
		switch {
		case s.Detached:
			return "a detached subtask always needs a human"
		case s.Model != "" && s.Model != parentModel:
			return fmt.Sprintf("%q pins model %s, not this session's", s.Goal, s.Model)
		case s.Effort != "" && effortRank(s.Effort) > effortRank(parentEffort):
			return fmt.Sprintf("%q pins effort %s, above this session's", s.Goal, s.Effort)
		case !machineprofile.IsStandard(s.Machine):
			return fmt.Sprintf("%q asks for the %s machine, which always needs a human", s.Goal, s.Machine)
		}
	}
	return ""
}

// effortRank orders efforts weakest first; "" (the model default) ranks below
// every explicit level, so a parent on the default can only hand down the default.
func effortRank(e poseidonv1alpha1.VesselEffort) int {
	return slices.Index(vesselspec.Efforts(), e)
}

// foldWorkStates is a conductor's work-state from its children's: done once every child
// is done, else building.
func foldWorkStates(states []string) string {
	for _, ws := range states {
		if ws != string(moduleapi.WorkDone) {
			return string(moduleapi.WorkBuilding)
		}
	}
	if len(states) == 0 {
		return string(moduleapi.WorkBuilding)
	}
	return string(moduleapi.WorkDone)
}

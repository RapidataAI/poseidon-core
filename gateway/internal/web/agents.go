package web

import (
	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
)

// vesselSelection is the agent a chat on v runs model on; "" is the vessel's own model.
func vesselSelection(v *poseidonv1alpha1.Vessel, model string) moduleapi.AgentSelection {
	if model == "" {
		model = v.Spec.Model
	}
	return moduleapi.AgentSelection{Provider: string(v.Spec.Provider), Harness: string(v.Spec.Harness), Model: model}
}

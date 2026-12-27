// Package all is core's operator composition: the harness adapters and credential repairers of the modules
// core compiles in. A deployment's operator starts from Options and appends its own modules' adapters.
package all

import (
	claudeoperator "github.com/RapidataAI/poseidon-core/gateway/modules/claude/operator"
	openrouteroperator "github.com/RapidataAI/poseidon-core/gateway/modules/openrouter/operator"
	"github.com/RapidataAI/poseidon-core/operator/run"
	"github.com/RapidataAI/poseidon-core/pkg/harness"
)

// Options are core's operator options: every core harness and the repairers its modules bring.
func Options() run.Options {
	return run.Options{
		Harnesses:           []harness.Harness{claudeoperator.Harness(), openrouteroperator.OpenCode()},
		CredentialRepairers: []run.CredentialRepairer{claudeoperator.RepairCredentialRef},
	}
}

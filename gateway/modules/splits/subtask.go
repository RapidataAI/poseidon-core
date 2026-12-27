package splits

import (
	"fmt"

	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"
)

// ProposedSubtask is one child (or detached root) a conductor proposes to spawn.
type ProposedSubtask struct {
	Repo       string `json:"repo,omitempty"`
	Goal       string `json:"goal"`
	SeedPrompt string `json:"seedPrompt,omitempty"`

	// model pins the child's model; empty inherits the parent's effective model at spawn time.
	Model string `json:"model,omitempty"`

	// provider pins the child's backend (human-approver only; empty inherits parent's).
	Provider poseidonv1alpha1.VesselProvider `json:"provider,omitempty"`

	// harness pins the child's agent binary (human-approver only; empty inherits parent's).
	Harness poseidonv1alpha1.VesselHarness `json:"harness,omitempty"`

	// effort pins the child's reasoning effort; empty inherits parent's.
	Effort poseidonv1alpha1.VesselEffort `json:"effort,omitempty"`

	// machine is the child's machine profile; empty is standard (never inherited).
	Machine string `json:"machine,omitempty"`

	// detached spawns the subtask as its own feature root (no parentRef/featureRef).
	Detached bool `json:"detached,omitempty"`

	// AutoApproved marks an auto-spawned child; omitted from wire so callers cannot claim it.
	AutoApproved bool `json:"-"`
}

// BootPrompt is the exact prompt a spawned child boots with; it must match the opening chat
// message verbatim for echo dedup.
func (s ProposedSubtask) BootPrompt() string {
	prompt := s.SeedPrompt
	if prompt == "" {
		prompt = s.Goal
	}
	if s.Repo != "" {
		prompt = fmt.Sprintf("Work in the %s repository.\n\n%s", s.Repo, prompt)
	}
	return prompt
}

package controller

import (
	claudeoperator "github.com/RapidataAI/poseidon-core/gateway/modules/claude/operator"
	openrouteroperator "github.com/RapidataAI/poseidon-core/gateway/modules/openrouter/operator"
	"github.com/RapidataAI/poseidon-core/pkg/harness"
)

// fakeHarness stands in for an out-of-tree module's harness: pod env of its own and a user-only secret.
var fakeHarness = harness.Pane(harness.PaneSpec{
	Name: "fake-cli",
	Caps: map[harness.Capability]harness.Support{
		harness.Readiness: harness.Fallback, harness.Deliver: harness.Fallback, harness.Confirm: harness.Fallback,
		harness.Observe: harness.Fallback, harness.Transcript: harness.Fallback, harness.Resume: harness.Native,
		harness.Ask: harness.Fallback, harness.Configure: harness.Native,
	},
	Wrapper:     "poseidon-cli-fake.sh",
	Composer:    harness.ComposerFilter,
	Env:         func(string) []harness.EnvVar { return []harness.EnvVar{{Name: "FAKE_HOME", Value: "/data/.fake"}} },
	UserOnlyEnv: []string{"FAKE_AUTH_JSON"},
})

func init() {
	if err := harness.Install(claudeoperator.Harness(), openrouteroperator.OpenCode(), fakeHarness); err != nil {
		panic(err)
	}
}

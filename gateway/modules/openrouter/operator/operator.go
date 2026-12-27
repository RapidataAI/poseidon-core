// Package operator is the OpenCode harness as the operator drives it. It imports
// core's pkg/ alone, so an operator binary links it cheaply.
package operator

import (
	"github.com/RapidataAI/poseidon-core/pkg/harness"
	"github.com/RapidataAI/poseidon-core/pkg/openrouterapi"
)

// OpenCodeID is a spec.harness value; never rename it.
const OpenCodeID = "opencode"

// OpenCodeDefaultModel is what a vessel launches on when none is named; keep it in step with
// frontend/src/modules/openrouter/models.ts and gateway/modules/openrouter/image/bin/poseidon-opencode-deliver.sh.
const OpenCodeDefaultModel = openrouterapi.ModelPrefix + "anthropic/claude-opus-5"

const (
	opencodeWrapperBin = "poseidon-cli-opencode.sh"
	opencodeDeliverBin = "poseidon-opencode-deliver.sh"
)

// OpenCode returns the OpenCode harness: its serve daemon takes each prompt, the pane only shows the turn.
func OpenCode() harness.Harness {
	return harness.Protocol(harness.ProtocolSpec{
		Name: OpenCodeID,
		Caps: map[harness.Capability]harness.Support{
			harness.Readiness: harness.Native, harness.Deliver: harness.Native, harness.Confirm: harness.Native,
			harness.Observe: harness.Fallback, harness.Transcript: harness.Fallback, harness.Resume: harness.Native,
			harness.Ask: harness.Fallback, harness.Configure: harness.Native,
		},
		Wrapper:      opencodeWrapperBin,
		Deliver:      opencodeDeliverBin,
		ModelDefault: "${OPENCODE_MODEL:-${POSEIDON_MODEL:-}}",
		// /api/health answers before the session surface serves writes, so readiness asks the latter.
		Ready: "tmux has-session -t " + harness.SessionTarget(harness.BaseSession) +
			` && curl -fsS -m 2` +
			` -u "opencode:$(cat "${POSEIDON_OPENCODE_PASSWORD_FILE:-/run/poseidon/opencode-password}" 2>/dev/null)"` +
			` "http://127.0.0.1:${POSEIDON_OPENCODE_PORT:-18790}/api/session" >/dev/null`,
		Approve: func(s harness.Session) string { return harness.KeysScript(s, "Enter") },
		// Must agree with the wrapper and the deliver helper.
		Env: func(string) []harness.EnvVar {
			return []harness.EnvVar{{Name: "POSEIDON_OPENCODE_PORT", Value: "18790"}}
		},
	})
}

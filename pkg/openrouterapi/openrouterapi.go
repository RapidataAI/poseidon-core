// Package openrouterapi is the contract of the openrouter module: the model prefix it claims and the key a
// vessel on it mounts. A harness module running OpenRouter models Requires "openrouter" and mounts the key with Keys.
package openrouterapi

import (
	"fmt"
	"net/http"

	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
)

// ModuleID is the openrouter module's id.
const ModuleID = "openrouter"

// ModelPrefix marks a model id whose backend is OpenRouter.
const ModelPrefix = "openrouter/"

// KeyKind is the credential kind of the OpenRouter key.
const KeyKind = "openrouter"

// KeyEnv is the env var a vessel mounts the OpenRouter key as.
const KeyEnv = "OPENROUTER_API_KEY"

// CredentialKind is the OpenRouter key the openrouter module declares in Manifest.CredentialKinds.
var CredentialKind = moduleapi.CredentialKind{
	Kind: KeyKind, EnvKey: KeyEnv, Prefix: "sk-or-", PrefixHint: "OpenRouter key from openrouter.ai/settings/keys",
	Host: "openrouter.ai", Sharable: true, StatusKey: "hasOpenRouter", HintKey: "openRouterHint",
}

// Keys is the OpenRouter key a vessel mounts, for h.Agents().Keys.
func Keys(sel moduleapi.AgentSelection, via moduleapi.SpawnVia) []moduleapi.AgentKey {
	return []moduleapi.AgentKey{{Kind: KeyKind, Label: "OpenRouter", Missing: openRouterMissing(sel, via)}}
}

// openRouterMissing words the refusal as each surface always has.
func openRouterMissing(sel moduleapi.AgentSelection, via moduleapi.SpawnVia) *moduleapi.SpawnError {
	const code = "needs_openrouter_key"
	switch via {
	case moduleapi.ViaDashboard:
		return &moduleapi.SpawnError{Status: http.StatusPreconditionRequired, Code: code,
			Message: "This session runs on OpenRouter. Add an OpenRouter API key in Settings, " +
				"or ask an admin to install the shared one."}
	case moduleapi.ViaDecomposition:
		return &moduleapi.SpawnError{Status: http.StatusBadRequest, Code: code,
			Message: fmt.Sprintf("%q runs on OpenRouter — add an OpenRouter API key in Settings → Credentials, "+
				"or ask an admin to install the shared one", sel.Model)}
	}
	return &moduleapi.SpawnError{Status: http.StatusPreconditionRequired, Code: code,
		Message: "This vessel runs on OpenRouter. Add an OpenRouter API key in Settings, " +
			"or ask an admin to install the shared one."}
}

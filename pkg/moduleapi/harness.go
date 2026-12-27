package moduleapi

import (
	"cmp"
	"fmt"
	"path"
	"slices"
	"strings"

	"github.com/RapidataAI/poseidon-core/pkg/harness"
)

// The kinds a harness's tool names map to (Harness.ToolKinds): what a chat's "What I did" makes of a call.
const (
	ToolSkip      = "skip" // a question to the human, which the chat shows as its own card
	ToolShell     = "shell"
	ToolRead      = "read"
	ToolSearch    = "search"
	ToolFind      = "find"
	ToolEdit      = "edit"
	ToolWrite     = "write"
	ToolFetch     = "fetch"
	ToolWebSearch = "web_search"
	ToolDelegate  = "delegate"
	ToolPlan      = "plan"
)

var toolKinds = []string{ToolSkip, ToolShell, ToolRead, ToolSearch, ToolFind, ToolEdit, ToolWrite, ToolFetch,
	ToolWebSearch, ToolDelegate, ToolPlan}

// Harness describes one agent CLI a module runs in a vessel's pane: what core asks of it before a
// spawn, while its chats run, and when a conversation is forked or kept.
type Harness struct {
	// ID is the spec.harness value; the module's Agents.Harnesses must list it.
	ID string
	// DefaultModel is what a spawn naming the harness but no model launches on; "" is the pod's own default.
	DefaultModel string
	// DefaultProvider is what an unnamed provider resolves to; "" keeps the caller's when Providers
	// lists it or it is empty, else takes Providers[0].
	DefaultProvider string
	// Providers are the spec.provider values it pairs with; empty pairs with NativeProvider alone and stores none.
	Providers []string
	// Adapter is the operator's adapter for the harness, named ID; its Fork and Rewind are the chats' caps.
	Adapter harness.Harness
	// ValidateModel refuses a provider or model the harness cannot launch on; nil accepts all.
	// Spawn surfaces skip it for an empty model, which reaches it only from a fleet vessel's inheritance.
	ValidateModel func(provider, model string) error
	// ExclusiveModelPrefix marks model ids only this harness runs, and that it runs alone.
	ExclusiveModelPrefix string
	// ToolKinds maps its tool names, lower-cased, to a Tool* kind.
	ToolKinds map[string]string
	// InjectedPromptPrefixes open a turn.started prompt the CLI injects itself (a reminder, a command's output),
	// which the chat never shows as the person's message.
	InjectedPromptPrefixes []string
	// TranscriptStores are the conversation stores a whole fork carries, relative to DATA_DIR.
	TranscriptStores []string
	// ChatFiles is what a fork of one chat carries of its vessel's snapshot: keep reports a path, relative
	// to DATA_DIR, as the chat sessionKey names, whose pane entry names transcript ("" for none). nil carries none.
	ChatFiles func(sessionKey, transcript string) (keep func(path string) bool)
	// ReservedEnv and ReservedEnvPrefixes name env vars no secret layer may set; UserOnlySecrets
	// are personal credentials only the user layer may.
	ReservedEnv, ReservedEnvPrefixes, UserOnlySecrets []string
}

// HarnessCaps are the conversation features core offers on a harness's chats.
type HarnessCaps struct{ Fork, Rewind bool }

// Caps are what h's Adapter forks and rewinds; a nil Adapter offers neither.
func (h Harness) Caps() HarnessCaps {
	f, fork := h.Adapter.(harness.Forker)
	r, rewind := h.Adapter.(harness.Rewinder)
	return HarnessCaps{Fork: fork && f.Forks(), Rewind: rewind && r.Rewinds()}
}

// ResolveProvider settles the provider a vessel on h runs on: named is whether the caller chose provider,
// else h may replace it; with no Providers h pairs with NativeProvider alone and stores "".
func (h Harness) ResolveProvider(provider string, named bool) (string, error) {
	if IsNativeProvider(provider) {
		provider = NativeProvider
	}
	if len(h.Providers) == 0 {
		if named && provider != NativeProvider {
			return "", fmt.Errorf("harness %s cannot pair with provider %q", h.ID, provider)
		}
		return "", nil
	}
	if named {
		if slices.Contains(h.Providers, provider) {
			return provider, nil
		}
		if h.ValidateModel != nil {
			if err := h.ValidateModel(provider, h.DefaultModel); err != nil {
				return "", err
			}
		}
		return "", fmt.Errorf("harness %s cannot pair with provider %q", h.ID, provider)
	}
	switch {
	case h.DefaultProvider != "":
		return h.DefaultProvider, nil
	case provider == "" || slices.Contains(h.Providers, provider):
		return provider, nil
	}
	return h.Providers[0], nil
}

func (h Harness) validate(harnesses []string) error {
	switch {
	case !slices.Contains(harnesses, h.ID):
		return fmt.Errorf("harness %q is described but not in Agents.Harnesses", h.ID)
	case h.Adapter == nil || h.Adapter.Name() != h.ID:
		return fmt.Errorf("harness %s: want an Adapter named %s", h.ID, h.ID)
	case h.DefaultProvider != "" && !slices.Contains(h.Providers, h.DefaultProvider):
		return fmt.Errorf("harness %s: default provider %q is not one of its providers", h.ID, h.DefaultProvider)
	}
	if h.ValidateModel != nil && h.DefaultModel != "" {
		if err := h.ValidateModel(cmp.Or(h.DefaultProvider, NativeProvider), h.DefaultModel); err != nil {
			return fmt.Errorf("harness %s refuses its own default model: %w", h.ID, err)
		}
	}
	for name, kind := range h.ToolKinds {
		if name != strings.ToLower(name) || !slices.Contains(toolKinds, kind) {
			return fmt.Errorf("harness %s: tool %q maps to %q: want a lower-case name and a Tool* kind", h.ID, name, kind)
		}
	}
	for _, s := range h.TranscriptStores {
		if c := path.Clean(s); s == "" || path.IsAbs(s) || c == "." || strings.HasPrefix(c, "..") {
			return fmt.Errorf("harness %s: transcript store %q must sit below DATA_DIR", h.ID, s)
		}
	}
	for _, env := range slices.Concat(h.ReservedEnv, h.ReservedEnvPrefixes, h.UserOnlySecrets) {
		if !envPattern.MatchString(env) {
			return fmt.Errorf("harness %s: env %q is not an env var name", h.ID, env)
		}
	}
	return nil
}

func validateHarnesses(hs []Harness, ids AgentIDs) error {
	for i, h := range hs {
		if err := h.validate(ids.Harnesses); err != nil {
			return err
		}
		if slices.ContainsFunc(hs[:i], func(o Harness) bool { return o.ID == h.ID }) {
			return fmt.Errorf("harness %s is described twice", h.ID)
		}
	}
	for _, id := range ids.Harnesses {
		if !slices.ContainsFunc(hs, func(h Harness) bool { return h.ID == id }) {
			return fmt.Errorf("harness %s is in Agents.Harnesses but not described", id)
		}
	}
	return nil
}

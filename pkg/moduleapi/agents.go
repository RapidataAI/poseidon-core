package moduleapi

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"
)

// NativeProvider is the spec.provider of a vessel whose harness reaches its model directly, through no
// provider proxy. It stores "claude" so the previous release can read it; "native" is accepted on input.
const NativeProvider = "claude"

// IsNativeProvider reports whether p names the native provider in either spelling; compare with it,
// never with NativeProvider. No module may declare either spelling as a provider.
func IsNativeProvider(p string) bool { return p == NativeProvider || p == nativeProviderAlias }

const nativeProviderAlias = "native"

// AgentIDs are the providers, harnesses and model families a module serves. They are written onto
// Vessel CRs: never rename one.
type AgentIDs struct {
	// Providers are spec.provider values ("acme").
	Providers []string
	// Harnesses are spec.harness values ("acme-cli").
	Harnesses []string
	// ModelPrefixes claim every model id that starts with one ("openrouter/"); an id no prefix
	// claims is core's.
	ModelPrefixes []string
}

// IsZero reports whether a declares nothing.
func (a AgentIDs) IsZero() bool {
	return len(a.Providers) == 0 && len(a.Harnesses) == 0 && len(a.ModelPrefixes) == 0
}

// Names reports whether sel asks for one of a's ids.
func (a AgentIDs) Names(sel AgentSelection) bool {
	return slices.Contains(a.Providers, sel.Provider) || slices.Contains(a.Harnesses, sel.Harness) ||
		slices.ContainsFunc(a.ModelPrefixes, func(p string) bool { return strings.HasPrefix(sel.Model, p) })
}

// Overlaps reports an id or model prefix a and b both claim, "" when they share none.
func (a AgentIDs) Overlaps(b AgentIDs) string {
	for _, p := range a.Providers {
		if slices.Contains(b.Providers, p) {
			return "provider " + p
		}
	}
	for _, h := range a.Harnesses {
		if slices.Contains(b.Harnesses, h) {
			return "harness " + h
		}
	}
	for _, p := range a.ModelPrefixes {
		for _, q := range b.ModelPrefixes {
			if strings.HasPrefix(p, q) || strings.HasPrefix(q, p) {
				return "model prefix " + p
			}
		}
	}
	return ""
}

func (a AgentIDs) validate() error {
	for _, list := range []struct {
		what string
		ids  []string
	}{{"provider", a.Providers}, {"harness", a.Harnesses}} {
		for i, id := range list.ids {
			switch {
			case !idPattern.MatchString(id) || len(id) > maxAgentID:
				return fmt.Errorf("%s %q: want lower-case words joined by '-', at most %d long", list.what, id, maxAgentID)
			case list.what == "provider" && IsNativeProvider(id):
				return fmt.Errorf("provider %q is the native provider, which a harness lists in its descriptor", id)
			case slices.Contains(list.ids[:i], id):
				return fmt.Errorf("%s %q is declared twice", list.what, id)
			}
		}
	}
	for i, p := range a.ModelPrefixes {
		switch {
		case p == "" || strings.ContainsAny(p, " \t\n"):
			return fmt.Errorf("model prefix %q: want a non-empty id prefix without spaces", p)
		}
		for _, q := range a.ModelPrefixes[:i] {
			if strings.HasPrefix(p, q) || strings.HasPrefix(q, p) {
				return fmt.Errorf("model prefixes %q and %q overlap", q, p)
			}
		}
	}
	return nil
}

// AgentSelection is the agent a spawn runs, as its surface resolved it: an empty Harness names none.
type AgentSelection struct {
	Provider string
	Harness  string
	Model    string
}

// SpawnVia is the surface a spawn came through, so a module words a refusal as that surface does.
type SpawnVia string

// The surfaces core spawns through.
const (
	ViaDashboard     SpawnVia = "dashboard"     // POST /api/sessions
	ViaSpawner       SpawnVia = "spawner"       // a module's Host.Spawner()
	ViaDecomposition SpawnVia = "decomposition" // an approved split's children
)

// AgentKey is a model API key core stores (Settings → Credentials) and mounts into the vessel:
// the owner's own, else the deployment's shared one. The module never sees the key.
type AgentKey struct {
	// Kind is core's credential kind ("openrouter").
	Kind string
	// Label names the key in core's lookup errors ("failed to check OpenRouter credential").
	Label string
	// Missing is the refusal when neither the owner nor the deployment has one.
	Missing *SpawnError
}

// AgentKeys names the keys a vessel on sel mounts. Core asks it only for a selection that names
// one of the module's ids, after refusing any id whose module is off.
type AgentKeys func(sel AgentSelection, via SpawnVia) []AgentKey

// AgentMountRequest is a vessel about to mount its owner's credentials.
type AgentMountRequest struct {
	Sel     AgentSelection
	Via     SpawnVia
	OwnerID string
	// Choice is the entry the person picked for this module's credential; "" leaves it to the module.
	Choice string
	// Mounted is what the vessel mounts from this owner's Secret now, env var to data key; nil on a spawn,
	// so a re-mount for another module's switch keeps this module's pin.
	Mounted map[string]string
	// Own reports whether Sel names one of the module's ids: core drops a refusal for any other vessel.
	Own bool
}

// AgentMounts names which of keys, the module's keys in the owner's credential Secret (PersonCredentials),
// a vessel mounts, each as the env var it maps to; nil mounts none. refuse stops the spawn.
type AgentMounts func(ctx context.Context, req AgentMountRequest, keys map[string][]byte) (env map[string]string, refuse *SpawnError)

// AgentReport is an idle report from a vessel on one of the module's harnesses.
type AgentReport struct {
	Chat ChatRef
	// Ended is the report that ended the chat's turn, not a repeat of one; or, with a usage limit's ErrorKind,
	// the first subagent of an idle chat to die on it.
	Ended bool
	// Reason is how the turn ended ("completed", "error", "interrupted"); ErrorKind is the harness's own name for its error.
	Reason, ErrorKind string
	// RateLimits is the report's rateLimits object as the harness sent it; nil without one.
	RateLimits json.RawMessage
}

// UsageLimit is the window whose usage limit ended a chat's turn and when it resets; core decides
// whether to continue the chat then.
type UsageLimit struct {
	ResetsAt time.Time
	Window   time.Duration
}

// AgentReports hears an AgentReport after core recorded it; a non-nil answer names the usage limit
// that ended the reported turn.
type AgentReports func(ctx context.Context, r AgentReport) *UsageLimit

// AgentPoint is where a module serves the ids its Manifest.Agents declares: while it is off
// core refuses a spawn naming one of them, by the module's id.
type AgentPoint interface {
	// Keys registers fn, during Provision only.
	Keys(fn AgentKeys)
	// Mounts registers fn, during Provision only; core asks it for every vessel while the module is on.
	Mounts(fn AgentMounts)
	// Reports registers fn, during Provision only.
	Reports(fn AgentReports)
	// Check refuses sel as a spawn would: 400 invalid_harness for a harness no module declares, and
	// module_disabled or module_unavailable for one whose module is off or failed.
	Check(sel AgentSelection) *SpawnError
	// Send sends req to kind's own API host with the key of kind ownerID's vessels mount (theirs,
	// else the deployment's shared one) as its bearer; the module never sees it. ErrNoCredentials: none.
	Send(ctx context.Context, kind, ownerID string, req *http.Request) (*http.Response, error)
	// Harness is the descriptor of harness id, whichever module describes it.
	Harness(id string) (Harness, bool)
	// TranscriptStores are every described harness's, which a whole fork carries.
	TranscriptStores() []string
}

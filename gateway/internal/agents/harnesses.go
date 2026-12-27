package agents

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"

	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
)

// described is what one module says about the harnesses it brings.
type described struct {
	module    string
	ids       moduleapi.AgentIDs
	harnesses []moduleapi.Harness
}

// catalog holds the compiled-in modules' descriptors, process-wide: they are facts of the binary,
// read by the secret layers and the tool log as much as by a spawn.
var catalog struct {
	mu      sync.RWMutex
	modules []described
	// keyEnv is each module's credential kinds' env keys, which a vessel mounts and no secret layer may set.
	keyEnv map[string][]string
}

// ReserveKeyEnv records a compiled-in module's credential kinds' env keys, on or off, replacing what it
// recorded before; ReservedEnv then refuses them to every secret layer.
func ReserveKeyEnv(module string, keys []string) {
	catalog.mu.Lock()
	defer catalog.mu.Unlock()
	if catalog.keyEnv == nil {
		catalog.keyEnv = map[string][]string{}
	}
	catalog.keyEnv[module] = slices.Clone(keys)
}

func reservedKeyEnv(name string) bool {
	catalog.mu.RLock()
	defer catalog.mu.RUnlock()
	for _, keys := range catalog.keyEnv {
		if slices.Contains(keys, name) {
			return true
		}
	}
	return false
}

// Describe records a compiled-in module's harness descriptors and agent ids, on or off, replacing
// what it described before.
func Describe(module string, ids moduleapi.AgentIDs, harnesses []moduleapi.Harness) {
	catalog.mu.Lock()
	defer catalog.mu.Unlock()
	catalog.modules = slices.DeleteFunc(catalog.modules, func(d described) bool { return d.module == module })
	catalog.modules = append(catalog.modules, described{module: module, ids: ids, harnesses: harnesses})
}

func everyDescribed() []described {
	catalog.mu.RLock()
	defer catalog.mu.RUnlock()
	return slices.Clone(catalog.modules)
}

func everyHarness() []moduleapi.Harness {
	var out []moduleapi.Harness
	for _, d := range everyDescribed() {
		out = append(out, d.harnesses...)
	}
	return out
}

// Harness is the descriptor of harness id; ok is false for one nobody describes, the empty id included.
func Harness(id string) (moduleapi.Harness, bool) {
	id = strings.TrimSpace(id)
	for _, h := range everyHarness() {
		if h.ID == id {
			return h, true
		}
	}
	return moduleapi.Harness{ID: id}, false
}

// Forks reports whether a chat on harness can be forked at a turn.
func Forks(harness string) bool {
	h, _ := Harness(harness)
	return h.Caps().Fork
}

// Rewinds reports whether a chat on harness can be rewound to a turn.
func Rewinds(harness string) bool {
	h, _ := Harness(harness)
	return h.Caps().Rewind
}

// ToolKind is what tool does on harness: its own name first, else any described harness's, so a
// call logged without its harness still reads; "" for a tool nobody names.
func ToolKind(harness, tool string) string {
	name := strings.ToLower(tool)
	if h, ok := Harness(harness); ok {
		if k := h.ToolKinds[name]; k != "" {
			return k
		}
	}
	for _, h := range everyHarness() {
		if k := h.ToolKinds[name]; k != "" {
			return k
		}
	}
	return ""
}

// TranscriptStores are every described harness's conversation stores, which a whole fork carries.
func TranscriptStores() []string {
	var out []string
	for _, h := range everyHarness() {
		for _, s := range h.TranscriptStores {
			if !slices.Contains(out, s) {
				out = append(out, s)
			}
		}
	}
	return out
}

// ReservedEnv reports whether any described harness, or any module's credential kind, reserves env var name,
// upper-cased.
func ReservedEnv(name string) bool {
	up := strings.ToUpper(name)
	return reservedKeyEnv(up) || slices.ContainsFunc(everyHarness(), func(h moduleapi.Harness) bool {
		return slices.Contains(h.ReservedEnv, up) ||
			slices.ContainsFunc(h.ReservedEnvPrefixes, func(p string) bool { return strings.HasPrefix(up, p) })
	})
}

// UserOnlySecret reports whether name is a personal credential a harness takes from the user layer alone.
func UserOnlySecret(name string) bool {
	up := strings.ToUpper(name)
	return slices.ContainsFunc(everyHarness(), func(h moduleapi.Harness) bool {
		return slices.Contains(h.UserOnlySecrets, up)
	})
}

// ResolveProvider settles the provider a vessel on harness runs on; named is whether the caller
// chose provider, else harness may replace it with its own.
func ResolveProvider(harness, provider string, named bool) (string, error) {
	h, ok := Harness(harness)
	if !ok && named && !moduleapi.IsNativeProvider(provider) {
		if ph := ProviderHarness(provider); ph != "" {
			return "", fmt.Errorf("harness %s cannot pair with provider %q: only harness %s runs on provider %s",
				h.ID, provider, ph, provider)
		}
		return "", fmt.Errorf("harness %s cannot pair with provider %q: no described harness runs on it", h.ID, provider)
	}
	return h.ResolveProvider(provider, named)
}

// ProviderHarness is the harness that runs on provider: the one named after it, else the first that
// pairs with it, else "".
func ProviderHarness(provider string) string {
	hs := everyHarness()
	if i := slices.IndexFunc(hs, func(h moduleapi.Harness) bool { return h.ID == provider }); i >= 0 {
		return hs[i].ID
	}
	if i := slices.IndexFunc(hs, func(h moduleapi.Harness) bool { return slices.Contains(h.Providers, provider) }); i >= 0 {
		return hs[i].ID
	}
	return ""
}

// ValidateModel refuses a model harness cannot launch on with provider, or one another harness
// runs alone.
func ValidateModel(harness, provider, model string) error {
	h, _ := Harness(harness)
	if moduleapi.IsNativeProvider(provider) {
		provider = moduleapi.NativeProvider
	}
	if h.ValidateModel != nil {
		if err := h.ValidateModel(provider, model); err != nil {
			return err
		}
	}
	for _, o := range everyHarness() {
		if o.ID != h.ID && o.ExclusiveModelPrefix != "" && strings.HasPrefix(model, o.ExclusiveModelPrefix) {
			return fmt.Errorf("a %s model runs only in the %s harness — pick it for %q", o.ExclusiveModelPrefix, o.ID, model)
		}
	}
	return nil
}

// DefaultAgent is what a spawn naming no harness, provider or model runs: harness with the
// provider and model it implies.
func DefaultAgent(harness string) (h, provider, model string) {
	d, _ := Harness(harness)
	provider, _ = d.ResolveProvider("", false)
	return harness, provider, d.DefaultModel
}

// ErrNoHarness refuses a spawn that names no harness on a gateway without POSEIDON_DEFAULT_HARNESS.
var ErrNoHarness = errors.New("the request names no harness, and this gateway has no default harness (POSEIDON_DEFAULT_HARNESS)")

// ApplyDefaultHarness fills an empty harness with def; a request naming no agent at all takes def's
// provider and model too (DefaultAgent). ErrNoHarness when neither names a harness.
func ApplyDefaultHarness(def, harness, provider, model string) (h, p, m string, err error) {
	h, p, m = strings.TrimSpace(harness), strings.TrimSpace(provider), strings.TrimSpace(model)
	switch {
	case h != "":
	case def == "":
		return "", "", "", ErrNoHarness
	case p == "" && m == "":
		h, p, m = DefaultAgent(def)
	default:
		h = def
	}
	return h, p, m, nil
}

// DefaultModel is what a vessel on harness launches on when nobody named a model.
func DefaultModel(harness string) string {
	d, _ := Harness(harness)
	return d.DefaultModel
}

// ModelProvider is the provider model belongs to: the one whose owner claims its prefix and
// brings a provider, else NativeProvider.
func ModelProvider(model string) string {
	for _, d := range everyDescribed() {
		if len(d.ids.Providers) > 0 && slices.ContainsFunc(d.ids.ModelPrefixes, func(p string) bool {
			return strings.HasPrefix(model, p)
		}) {
			return d.ids.Providers[0]
		}
	}
	return moduleapi.NativeProvider
}

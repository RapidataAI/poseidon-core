package extpoints

import (
	"slices"

	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
	"github.com/RapidataAI/poseidon-core/pkg/obs"
)

// NamedCredentialsOverlay is a credential-status overlay and the module that registered it.
type NamedCredentialsOverlay struct {
	Module  string
	Overlay moduleapi.CredentialsOverlay
}

// Credentials is GET /api/user/credentials' registry: the keys modules add to it.
type Credentials struct {
	gate
	coreKeys map[string]bool
	keys     map[string]string // overlay key -> module
	overlays []NamedCredentialsOverlay
}

// NewCredentials returns an open registry that refuses coreKeys as overlay keys.
func NewCredentials(coreKeys []string) *Credentials {
	c := &Credentials{coreKeys: map[string]bool{}, keys: map[string]string{}}
	for _, k := range coreKeys {
		c.coreKeys[k] = true
	}
	return c
}

// Register commits module's overlays, or none when a key collides with core's or another module's.
func (c *Credentials) Register(module string, overlays []moduleapi.CredentialsOverlay) error {
	c.mustOpen("credentials overlay of " + module)
	var keys []string
	for _, o := range overlays {
		if o.Read == nil || len(o.Keys) == 0 {
			return errorf(module, "a credentials overlay needs keys and a Read")
		}
		for _, k := range o.Keys {
			switch {
			case !overlayKey.MatchString(k):
				return errorf(module, "credentials overlay key %q: want a camelCase JSON key", k)
			case c.coreKeys[k]:
				return errorf(module, "credentials overlay key %q is a core credentials field", k)
			case c.keys[k] != "":
				return errorf(module, "credentials overlay key %q is module %s's", k, c.keys[k])
			}
			keys = append(keys, k)
		}
	}
	if k, ok := dup(keys); ok {
		return errorf(module, "credentials overlay key %q registered twice", k)
	}
	for _, o := range overlays {
		c.overlays = append(c.overlays, NamedCredentialsOverlay{Module: module, Overlay: o})
		for _, k := range o.Keys {
			c.keys[k] = module
		}
	}
	return nil
}

// Withdraw removes module's credential overlays and releases its key reservations.
func (c *Credentials) Withdraw(module string) {
	if c == nil {
		return
	}
	c.overlays = slices.DeleteFunc(c.overlays, func(o NamedCredentialsOverlay) bool { return o.Module == module })
	for k, m := range c.keys {
		if m == module {
			delete(c.keys, k)
		}
	}
}

// Overlays are the running modules' credential-status overlays, in registration order; nil-safe.
func (c *Credentials) Overlays() []NamedCredentialsOverlay {
	if c == nil {
		return nil
	}
	return live(&c.gate, c.overlays, func(o NamedCredentialsOverlay) string { return o.Module })
}

// Metrics is where overlay outcomes are recorded; nil-safe.
func (c *Credentials) Metrics() *obs.GatewayMetrics {
	if c == nil {
		return nil
	}
	return c.metrics
}

package moduleapi

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
)

// CredentialKind is a key a person stores in Settings → Credentials, which an admin may also install for the
// whole deployment; AgentKey.Kind mounts it. Core keeps it under EnvKey in the person's credential Secret.
type CredentialKind struct {
	// Kind is the permanent route and request segment ("openrouter" in PUT /api/shared/credentials/openrouter).
	Kind string
	// EnvKey is the Secret data key and the env var a vessel mounts it as.
	EnvKey string
	// Prefix is what a valid key starts with; "" accepts any. PrefixHint says where to get one.
	Prefix, PrefixHint string
	// Host is the one API host AgentPoint.Send sends the key to; "" never sends it.
	Host string
	// Sharable lets an admin install a deployment-wide key every owner without one falls back to.
	Sharable bool
	// StatusKey is its boolean in GET /api/user/credentials and /api/shared/credentials ("hasOpenRouter").
	StatusKey string
	// HintKey carries the shared key's masked last four characters in /api/shared/credentials; "" none.
	HintKey string
}

// reservedStatusKeys are what /api/shared/credentials itself writes beside the kinds' keys.
var reservedStatusKeys = []string{"setBy", "setAt", "canManage"}

var (
	jsonKeyPattern = regexp.MustCompile(`^[a-z][a-zA-Z0-9]*$`)
	hostPattern    = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]*[a-z0-9])?(\.[a-z0-9]([a-z0-9-]*[a-z0-9])?)+$`)
)

func (k CredentialKind) validate() error {
	switch {
	case !verbPattern.MatchString(k.Kind):
		return fmt.Errorf("credential kind %q: want lower-case words joined by '-'", k.Kind)
	case !envPattern.MatchString(k.EnvKey):
		return fmt.Errorf("credential kind %s: env key %q is not an env var name", k.Kind, k.EnvKey)
	case !jsonKeyPattern.MatchString(k.StatusKey):
		return fmt.Errorf("credential kind %s: status key %q: want a camelCase JSON key", k.Kind, k.StatusKey)
	case k.HintKey != "" && (!jsonKeyPattern.MatchString(k.HintKey) || !k.Sharable || k.HintKey == k.StatusKey):
		return fmt.Errorf("credential kind %s: hint key %q needs a camelCase key of its own on a sharable kind", k.Kind, k.HintKey)
	case slices.Contains(reservedStatusKeys, k.StatusKey) || slices.Contains(reservedStatusKeys, k.HintKey):
		return fmt.Errorf("credential kind %s: %v are the response's own keys", k.Kind, reservedStatusKeys)
	case k.Host != "" && !hostPattern.MatchString(k.Host):
		return fmt.Errorf("credential kind %s: host %q is not a bare host name", k.Kind, k.Host)
	case strings.ContainsAny(k.Prefix, " \t\r\n"):
		return fmt.Errorf("credential kind %s: prefix %q holds whitespace", k.Kind, k.Prefix)
	}
	return nil
}

// JSONKeys are the status keys the kind writes.
func (k CredentialKind) JSONKeys() []string {
	if k.HintKey == "" {
		return []string{k.StatusKey}
	}
	return []string{k.StatusKey, k.HintKey}
}

func checkCredentialKinds(kinds []CredentialKind) error {
	for i, k := range kinds {
		if err := k.validate(); err != nil {
			return err
		}
		for _, o := range kinds[:i] {
			if o.Kind == k.Kind || o.EnvKey == k.EnvKey || slices.ContainsFunc(o.JSONKeys(), func(key string) bool {
				return slices.Contains(k.JSONKeys(), key)
			}) {
				return fmt.Errorf("credential kinds %s and %s share a kind, env key or status key", o.Kind, k.Kind)
			}
		}
	}
	return nil
}

// Package claudecred is the layout of a user's Claude credential Secret (data keys, token list, the
// token a pod mounts), shared by the module's gateway half, which writes it, and its operator half.
package claudecred

import (
	"encoding/json"
	"strings"

	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"
)

// Env var names the agent images read at startup.
const (
	// OAuthEnvKey is the Claude Code OAuth token (subscription billing against
	// Pro/Max). Minted via `claude setup-token` and prefixed `sk-ant-oat`.
	OAuthEnvKey = "CLAUDE_CODE_OAUTH_TOKEN"
	// APIKeyEnvKey is the Anthropic API key (pay-per-token billing against the
	// Anthropic API). Prefixed `sk-ant-api`.
	APIKeyEnvKey = "ANTHROPIC_API_KEY"
)

const (
	// PoolKey is the Secret data key holding the token list; any other "claude-pool-" key is not core's.
	PoolKey = "claude-pool"
	// TokenKeyPrefix prefixes the Secret data key of each of the person's tokens.
	TokenKeyPrefix = "claude-token-"
)

// SecretNamePrefix prefixes every gateway-managed per-user credential Secret.
const SecretNamePrefix = "user-claude-"

// Mode identifies which Claude auth flavor a token uses. On a token list entry it
// also decides the env var the token is mounted under.
type Mode string

const (
	// ModeNone means no Claude credential is stored.
	ModeNone Mode = ""
	// ModeOAuth means a Claude Code OAuth token (subscription billing).
	ModeOAuth Mode = "oauth"
	// ModeAPIKey means an Anthropic API key (pay-per-token billing).
	ModeAPIKey Mode = "api-key"
)

// Token is one entry in a user's Claude token list. It never carries the token
// bytes: the manifest is returned to the dashboard as-is, and the bytes live
// under a separate Secret key only the gateway reads.
type Token struct {
	// ID is stable for the life of the entry and is what the dashboard's
	// update/delete calls address. Randomly generated.
	ID string `json:"id"`
	// Label is an optional human name ("personal", "work") so a
	// list of `sk-ant-…` tokens is tellable apart. Never used for routing.
	Label string `json:"label,omitempty"`
	// Default marks the entry new vessels mount; exactly one entry of a list has it.
	Default bool `json:"default,omitempty"`
	// Mode is the billing flavor, which also decides the env var the token is
	// mounted under (see EnvKey).
	Mode Mode `json:"mode"`
}

// DataKey is the Secret data key holding this entry's token bytes.
func (t Token) DataKey() string { return TokenKeyPrefix + t.ID }

// EnvKey is the environment variable the token must be mounted as. The two
// routes through Claude Code are not interchangeable, so this is derived from
// the mode rather than from where the bytes happen to be stored.
func (t Token) EnvKey() string {
	if t.Mode == ModeAPIKey {
		return APIKeyEnvKey
	}
	return OAuthEnvKey
}

// IsUserSecret reports whether a Secret name is a gateway-managed per-user
// credential Secret, as opposed to a shared bundle secret (e.g.
// "poseidon-credentials").
func IsUserSecret(name string) bool {
	return strings.HasPrefix(name, SecretNamePrefix)
}

// TokensFromData reads the token list out of a Secret's data, exactly one entry
// marked Default (a list with none reads its first entry as the default). Entries
// whose bytes are missing are dropped: an env entry pointing at an absent Secret
// key blocks pod startup with CreateContainerConfigError.
// No manifest, or a corrupt one, reads as no Claude credential: the owner re-adds a token.
func TokensFromData(data map[string][]byte) []Token {
	if len(data) == 0 {
		return nil
	}
	raw, ok := data[PoolKey]
	if !ok || len(raw) == 0 {
		return nil
	}
	var manifest []Token
	if err := json.Unmarshal(raw, &manifest); err != nil {
		return nil
	}
	out := make([]Token, 0, len(manifest))
	for _, t := range manifest {
		if t.ID == "" || len(data[t.DataKey()]) == 0 {
			continue
		}
		out = append(out, Token{ID: t.ID, Label: t.Label, Default: t.Default, Mode: NormalizeMode(t.Mode)})
	}
	return NormalizeDefault(out)
}

// NormalizeDefault leaves exactly one entry of tokens marked Default: the first marked, else the first.
func NormalizeDefault(tokens []Token) []Token {
	found := false
	for i := range tokens {
		tokens[i].Default = tokens[i].Default && !found
		found = found || tokens[i].Default
	}
	if !found && len(tokens) > 0 {
		tokens[0].Default = true
	}
	return tokens
}

// DefaultToken is the entry new vessels mount; ok is false for an empty list.
func DefaultToken(tokens []Token) (Token, bool) {
	for _, t := range tokens {
		if t.Default {
			return t, true
		}
	}
	if len(tokens) > 0 {
		return tokens[0], true
	}
	return Token{}, false
}

// NormalizeMode coerces an unrecognized mode to OAuth, the flavor a bare token
// paste produces.
func NormalizeMode(m Mode) Mode {
	if m == ModeAPIKey {
		return ModeAPIKey
	}
	return ModeOAuth
}

// Find returns the entry with the given Secret data key, which is how an
// already-pinned CredentialRef is resolved back to the person's connected account.
func Find(tokens []Token, dataKey string) (Token, bool) {
	if dataKey == "" {
		return Token{}, false
	}
	for _, t := range tokens {
		if t.DataKey() == dataKey {
			return t, true
		}
	}
	return Token{}, false
}

// Resolve returns the entry a pod should mount given the Secret's data and the
// data key its Vessel already pins: the pin while its bytes are there, else the
// default entry. Moving on every wake would switch a live session's account
// mid-conversation; keeping a deleted pin would wedge the pod on a missing key.
// redrawn reports that the pin was replaced; ok is false only for an empty list.
func Resolve(data map[string][]byte, pinnedKey string) (token Token, redrawn, ok bool) {
	tokens := TokensFromData(data)
	if t, found := Find(tokens, pinnedKey); found {
		return t, false, true
	}
	t, found := DefaultToken(tokens)
	if !found {
		return Token{}, false, false
	}
	return t, true, true
}

// PinnedKey extracts the Secret data key a Vessel's credential refs already
// pin, so a later resolution mounts the same account the spawn chose. Returns
// "" when no per-user ref is present or it mounts nothing.
func PinnedKey(refs []poseidonv1alpha1.CredentialRef) string {
	for _, ref := range refs {
		if !IsUserSecret(ref.SecretRef) {
			continue
		}
		for secretKey, envName := range ref.EnvMapping {
			if envName == OAuthEnvKey || envName == APIKeyEnvKey {
				return secretKey
			}
		}
	}
	return ""
}

// UserRefIndex returns the index of the per-user Claude CredentialRef, or -1
// when the Vessel carries none. Callers that rewrite the ref need the position,
// not just the key.
func UserRefIndex(refs []poseidonv1alpha1.CredentialRef) int {
	for i, ref := range refs {
		if !IsUserSecret(ref.SecretRef) {
			continue
		}
		for _, envName := range ref.EnvMapping {
			if envName == OAuthEnvKey || envName == APIKeyEnvKey {
				return i
			}
		}
	}
	return -1
}

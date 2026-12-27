package moduletest

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"

	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
)

// PersonCredentials implements moduleapi.Host: one in-memory Secret per subject, with core's prefix rule.
func (h *Host) PersonCredentials() moduleapi.PersonCredentials {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.creds.keys == nil {
		h.creds.keys = &PersonKeys{prefix: h.manifest.ID + "-", legacyKeys: slices.Clone(h.manifest.LegacyCredentialKeys)}
	}
	return h.creds.keys
}

// Credentials implements moduleapi.Host.
func (h *Host) Credentials() moduleapi.CredentialsPoint {
	h.useSeam(moduleapi.SeamCredentials)
	return testCredentials{h}
}

type credentialsArea struct {
	keys     *PersonKeys
	overlays []moduleapi.CredentialsOverlay
}

type testCredentials struct{ h *Host }

func (c testCredentials) Overlay(o moduleapi.CredentialsOverlay) {
	c.h.mu.Lock()
	defer c.h.mu.Unlock()
	if c.h.sealed || o.Read == nil || len(o.Keys) == 0 {
		panic("moduletest: a credentials overlay needs keys and a Read, in Provision")
	}
	c.h.creds.overlays = append(c.h.creds.overlays, o)
}

// CredentialStatus is what the module's overlays add to v's GET /api/user/credentials; an overlay
// that errs adds nothing, and an undeclared or nil key is left out, as core does.
func (h *Host) CredentialStatus(v moduleapi.Viewer) map[string]any {
	h.mu.Lock()
	overlays := h.creds.overlays
	h.mu.Unlock()
	out := map[string]any{}
	for _, o := range overlays {
		got, err := o.Read(moduleapi.WithViewer(context.Background(), v), v)
		if err != nil {
			continue
		}
		for k, val := range got {
			if val != nil && slices.Contains(o.Keys, k) {
				out[k] = val
			}
		}
	}
	return out
}

// PersonKeys is an in-memory moduleapi.PersonCredentials: one Secret per users.id, every key
// checked against the prefix.
type PersonKeys struct {
	prefix     string
	legacyKeys []string
	mu         sync.Mutex
	people     map[string]map[string][]byte
}

// NewPersonKeys is an empty store for keys under prefix, as Host.PersonCredentials gives a module.
func NewPersonKeys(prefix string) *PersonKeys { return &PersonKeys{prefix: prefix} }

// ByUser implements moduleapi.PersonCredentials.
func (p *PersonKeys) ByUser(_ context.Context, userID string) (map[string][]byte, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if s := p.people[userID]; s != nil {
		return maps.Clone(s), nil
	}
	return map[string][]byte{}, nil
}

// SecretName is the name BySecret knows userID's Secret by, as a vessel's CredentialRef names it.
func (p *PersonKeys) SecretName(userID string) string { return "person-" + userID }

// BySecret implements moduleapi.PersonCredentials.
func (p *PersonKeys) BySecret(_ context.Context, name string) (string, map[string][]byte, bool, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	userID, ok := strings.CutPrefix(name, "person-")
	if s := p.people[userID]; ok && s != nil {
		return userID, maps.Clone(s), true, nil
	}
	return "", nil, false, nil
}

// Mutate implements moduleapi.PersonCredentials.
func (p *PersonKeys) Mutate(_ context.Context, userID string, fn func(map[string][]byte) error) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if userID == "" {
		return fmt.Errorf("moduletest: empty user id")
	}
	keys := maps.Clone(p.people[userID])
	if keys == nil {
		keys = map[string][]byte{}
	}
	if err := fn(keys); err != nil {
		return err
	}
	for k := range keys {
		if !strings.HasPrefix(k, p.prefix) && !slices.Contains(p.legacyKeys, k) {
			return fmt.Errorf("%w: %q is not under %q", moduleapi.ErrCredentialKey, k, p.prefix)
		}
	}
	if len(keys) == 0 {
		delete(p.people, userID)
		return nil
	}
	if p.people == nil {
		p.people = map[string]map[string][]byte{}
	}
	p.people[userID] = keys
	return nil
}

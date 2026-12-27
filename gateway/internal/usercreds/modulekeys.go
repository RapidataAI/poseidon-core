package usercreds

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"

	corev1 "k8s.io/api/core/v1"
	kerrors "k8s.io/apimachinery/pkg/api/errors"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/RapidataAI/poseidon-core/pkg/ctxutil"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
)

// ModuleKeys is one module's moduleapi.PersonCredentials: keys under its prefix in each person's
// credential Secret, serialized per person+module via in-process mutex and optional advisory lock.
type ModuleKeys struct {
	s          *Store
	prefix     string
	legacyKeys []string
}

// ModuleKeys scopes the Store to keys under prefix; the module host derives prefix from the module id.
func (s *Store) ModuleKeys(prefix string) ModuleKeys { return ModuleKeys{s: s, prefix: prefix} }

// WithLegacyKeys grants read/migrate/delete access to non-core Secret keys outside the prefix.
func (m ModuleKeys) WithLegacyKeys(keys ...string) ModuleKeys {
	var clean []string
	for _, k := range keys {
		if k != "" && !m.s.isKindKey(k) {
			clean = append(clean, k)
		}
	}
	m.legacyKeys = clean
	return m
}

func (m ModuleKeys) owns(key string) bool {
	if m.s.isKindKey(key) {
		return false
	}
	return (m.prefix != "" && strings.HasPrefix(key, m.prefix)) || slices.Contains(m.legacyKeys, key)
}

func (m ModuleKeys) own(data map[string][]byte) map[string][]byte {
	out := map[string][]byte{}
	for k, v := range data {
		if m.owns(k) {
			out[k] = slices.Clone(v)
		}
	}
	return out
}

// ByUser implements moduleapi.PersonCredentials.
func (m ModuleKeys) ByUser(ctx context.Context, userID string) (map[string][]byte, error) {
	sec, ok, err := m.s.userSecret(ctxutil.WithoutValues(ctx), userID)
	if err != nil || !ok {
		return map[string][]byte{}, err
	}
	return m.own(sec.Data), nil
}

// BySecret implements moduleapi.PersonCredentials.
func (m ModuleKeys) BySecret(ctx context.Context, name string) (string, map[string][]byte, bool, error) {
	ctx = ctxutil.WithoutValues(ctx)
	if !IsUserSecret(name) {
		return "", nil, false, nil
	}
	var secret corev1.Secret
	if err := m.s.k8s.Get(ctx, client.ObjectKey{Namespace: m.s.namespace, Name: name}, &secret); err != nil {
		if kerrors.IsNotFound(err) {
			return "", nil, false, nil
		}
		return "", nil, false, fmt.Errorf("usercreds: get secret %s: %w", name, err)
	}
	userID := secret.Labels[LabelUserID]
	if secret.Labels[LabelManagedBy] != ManagedByGateway || userID == "" || SecretName(userID) != name {
		return "", nil, false, nil
	}
	return userID, m.own(secret.Data), true, nil
}

// Mutate implements moduleapi.PersonCredentials, serialized per secret+prefix.
func (m ModuleKeys) Mutate(ctx context.Context, userID string, fn func(map[string][]byte) error) error {
	ctx = ctxutil.WithoutValues(ctx)
	if userID == "" {
		return fmt.Errorf("usercreds: empty user id")
	}
	lockKey := "usercreds-module:" + m.prefix + SecretName(userID)
	return m.s.withKeyLock(ctx, lockKey, func(ctx context.Context) error {
		return m.s.mutateSecret(ctx, userID, func(secret *corev1.Secret) error {
			return m.apply(secret, fn)
		})
	})
}

func (m ModuleKeys) apply(secret *corev1.Secret, fn func(map[string][]byte) error) error {
	keys := m.own(secret.Data)
	if err := fn(keys); err != nil {
		return err
	}
	for k := range keys {
		if !m.owns(k) {
			return fmt.Errorf("%w: %q is not under %q or is a credential kind's", moduleapi.ErrCredentialKey, k, m.prefix)
		}
	}
	if secret.Data == nil {
		secret.Data = map[string][]byte{}
	}
	maps.DeleteFunc(secret.Data, func(k string, _ []byte) bool { return m.owns(k) })
	maps.Copy(secret.Data, keys)
	return nil
}

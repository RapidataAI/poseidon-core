// Package usercreds manages per-user credential Secrets keyed by hashed users.id.
package usercreds

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"

	corev1 "k8s.io/api/core/v1"
	kerrors "k8s.io/apimachinery/pkg/api/errors"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
)

const (
	LabelManagedBy   = "poseidon.codes/managed-by"
	LabelUserID      = "poseidon.codes/user-id"
	ManagedByGateway = "gateway"
)

const (
	MinTokenLen = 20
	MaxTokenLen = 2048
)

var (
	ErrInvalidToken = errors.New("usercreds: invalid token")
	ErrUnknownKind  = errors.New("usercreds: unknown credential kind")
)

// LockFunc runs fn while no other replica holds key (e.g., db.DB.WithLock).
type LockFunc func(ctx context.Context, key string, fn func(context.Context) error) error

// Store manages each person's credential Secret, named from their users.id.
type Store struct {
	k8s       client.Client
	namespace string
	lock      LockFunc
	kinds     []moduleapi.CredentialKind

	keyMu sync.Mutex
	locks map[string]*sync.Mutex
}

// NewStore returns a Store that reads and writes Secrets in namespace.
func NewStore(k8s client.Client, namespace string) *Store {
	return &Store{k8s: k8s, namespace: namespace}
}

// WithKinds sets the credential kinds people may store: the compiled modules' Manifest.CredentialKinds.
func (s *Store) WithKinds(kinds ...moduleapi.CredentialKind) *Store {
	s.kinds = kinds
	return s
}

// Kind is the declared kind named raw (case and surrounding space ignored); ErrUnknownKind otherwise.
func (s *Store) Kind(raw string) (moduleapi.CredentialKind, error) {
	name := strings.ToLower(strings.TrimSpace(raw))
	for _, k := range s.kinds {
		if k.Kind == name {
			return k, nil
		}
	}
	return moduleapi.CredentialKind{}, fmt.Errorf("%w: %q", ErrUnknownKind, raw)
}

// StatusKeys are the JSON keys Status and SharedStatus write; none on a nil Store.
func (s *Store) StatusKeys() []string {
	var out []string
	if s == nil {
		return nil
	}
	for _, k := range s.kinds {
		out = append(out, k.JSONKeys()...)
	}
	return out
}

// isKindKey reports whether key is the Secret data key of a declared kind.
func (s *Store) isKindKey(key string) bool {
	return slices.ContainsFunc(s.kinds, func(k moduleapi.CredentialKind) bool { return k.EnvKey == key })
}

// WithLock configures a cross-replica advisory lock used to serialize module credential mutations.
func (s *Store) WithLock(l LockFunc) *Store {
	s.lock = l
	return s
}

func (s *Store) withKeyLock(ctx context.Context, key string, fn func(context.Context) error) error {
	s.keyMu.Lock()
	if s.locks == nil {
		s.locks = map[string]*sync.Mutex{}
	}
	m, ok := s.locks[key]
	if !ok {
		m = &sync.Mutex{}
		s.locks[key] = m
	}
	s.keyMu.Unlock()

	m.Lock()
	defer m.Unlock()
	if s.lock != nil {
		return s.lock(ctx, key, fn)
	}
	return fn(ctx)
}

// SecretNamePrefix prefixes every per-user credential Secret; the names are stored on Vessels, never change it.
const SecretNamePrefix = "user-claude-"

// SecretName returns the deterministic DNS-1123 Secret name for a users.id.
func SecretName(userID string) string {
	sum := sha256.Sum256([]byte(userID))
	return SecretNamePrefix + hex.EncodeToString(sum[:])[:16]
}

// IsUserSecret reports whether name is a gateway-managed per-user credential Secret.
func IsUserSecret(name string) bool {
	return strings.HasPrefix(name, SecretNamePrefix)
}

// Status reports, per declared kind's StatusKey, whether userID has stored it (GET /api/user/credentials).
func (s *Store) Status(ctx context.Context, userID string) (map[string]any, error) {
	secret, ok, err := s.userSecret(ctx, userID)
	if err != nil {
		return nil, err
	}
	var data map[string][]byte
	if ok {
		data = secret.Data
	}
	out := make(map[string]any, len(s.kinds))
	for _, k := range s.kinds {
		out[k.StatusKey] = len(data[k.EnvKey]) > 0
	}
	return out, nil
}

// userSecret is userID's credential Secret, refusing one the gateway did not write for them.
func (s *Store) userSecret(ctx context.Context, userID string) (*corev1.Secret, bool, error) {
	if userID == "" {
		return nil, false, nil
	}
	name := SecretName(userID)
	var secret corev1.Secret
	if err := s.k8s.Get(ctx, client.ObjectKey{Namespace: s.namespace, Name: name}, &secret); err != nil {
		if kerrors.IsNotFound(err) {
			return nil, false, nil
		}
		return nil, false, fmt.Errorf("usercreds: get secret %s: %w", name, err)
	}
	if secret.Labels[LabelManagedBy] != ManagedByGateway || secret.Labels[LabelUserID] != userID {
		return nil, false, nil
	}
	return &secret, true, nil
}

// Set stores a credential on userID's Secret (preserving other kinds).
func (s *Store) Set(ctx context.Context, userID, kind, token string) error {
	if userID == "" {
		return fmt.Errorf("usercreds: empty user id")
	}
	k, err := s.Kind(kind)
	if err != nil {
		return err
	}
	if err := ValidateToken(k, token); err != nil {
		return err
	}
	return s.mutateSecret(ctx, userID, func(secret *corev1.Secret) error {
		secret.Data[k.EnvKey] = []byte(strings.TrimSpace(token))
		return nil
	})
}

// Delete removes kind from userID's Secret, deleting the Secret itself when no keys remain.
func (s *Store) Delete(ctx context.Context, userID, kind string) error {
	if userID == "" {
		return fmt.Errorf("usercreds: empty user id")
	}
	k, err := s.Kind(kind)
	if err != nil {
		return err
	}
	return s.mutateSecret(ctx, userID, func(secret *corev1.Secret) error {
		if _, ok := secret.Data[k.EnvKey]; !ok {
			return errNoChange
		}
		delete(secret.Data, k.EnvKey)
		return nil
	})
}

// OwnerSecret names userID's credential Secret (agents.OwnerSecrets); ok is false when they have none.
func (s *Store) OwnerSecret(ctx context.Context, userID string) (string, bool, error) {
	secret, ok, err := s.userSecret(ctx, userID)
	if err != nil || !ok {
		return "", false, err
	}
	return secret.Name, true, nil
}

// ValidateToken checks structural bounds and the kind's prefix before persistence.
func ValidateToken(kind moduleapi.CredentialKind, token string) error {
	token = strings.TrimSpace(token)
	if len(token) < MinTokenLen {
		return fmt.Errorf("%w: token too short", ErrInvalidToken)
	}
	if len(token) > MaxTokenLen {
		return fmt.Errorf("%w: token too long", ErrInvalidToken)
	}
	if strings.ContainsAny(token, " \t\n\r") {
		return fmt.Errorf("%w: token must not contain whitespace", ErrInvalidToken)
	}
	if !strings.HasPrefix(token, kind.Prefix) {
		hint := ""
		if kind.PrefixHint != "" {
			hint = " (" + kind.PrefixHint + ")"
		}
		return fmt.Errorf("%w: expected %s prefix%s", ErrInvalidToken, kind.Prefix, hint)
	}
	return nil
}

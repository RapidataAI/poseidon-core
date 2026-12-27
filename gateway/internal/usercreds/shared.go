package usercreds

import (
	"context"
	"fmt"
	"maps"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	kerrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
)

// SharedSecretName holds deployment-wide fallback credentials mounted only when a user has no personal key.
const SharedSecretName = "poseidon-shared-agent-credentials"

const (
	AnnotationSharedSetBy = "poseidon.codes/shared-set-by"
	AnnotationSharedSetAt = "poseidon.codes/shared-set-at"
)

// ErrNotSharable is returned when a caller tries to store a credential kind
// that is deliberately personal-only.
var ErrNotSharable = fmt.Errorf("usercreds: credential kind cannot be shared")

// hint masks a credential down to what a human needs to tell two keys apart.
// Four trailing characters is the same shape every provider's own dashboard
// shows, and is far too little to reconstruct a key from.
func hint(token []byte) string {
	if len(token) < 4 {
		return ""
	}
	return "…" + string(token[len(token)-4:])
}

// SharedStatus reports each sharable kind's StatusKey and HintKey, and the last write's setBy and setAt
// (GET /api/shared/credentials). A missing Secret is the normal state before an admin sets one.
func (s *Store) SharedStatus(ctx context.Context) (map[string]any, error) {
	secret, err := s.sharedSecret(ctx)
	if err != nil {
		return nil, err
	}
	var data map[string][]byte
	var notes map[string]string
	if secret != nil {
		data, notes = secret.Data, secret.Annotations
	}
	out := map[string]any{}
	for _, k := range s.kinds {
		if !k.Sharable {
			continue
		}
		key := data[k.EnvKey]
		out[k.StatusKey] = len(key) > 0
		if h := hint(key); k.HintKey != "" && h != "" {
			out[k.HintKey] = h
		}
	}
	for key, note := range map[string]string{"setBy": AnnotationSharedSetBy, "setAt": AnnotationSharedSetAt} {
		if v := notes[note]; v != "" {
			out[key] = v
		}
	}
	return out, nil
}

// sharedSecret loads the shared Secret, reporting (nil, nil) when it does not
// exist yet.
func (s *Store) sharedSecret(ctx context.Context) (*corev1.Secret, error) {
	var secret corev1.Secret
	err := s.k8s.Get(ctx, client.ObjectKey{Namespace: s.namespace, Name: SharedSecretName}, &secret)
	if kerrors.IsNotFound(err) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("usercreds: get shared credential secret: %w", err)
	}
	return &secret, nil
}

// SetShared stores a deployment-wide credential, replacing whatever was there.
// actorEmail is recorded for provenance and may be empty.
//
// The write is validated with the same ValidateToken the personal path uses:
// a shared key that fails at boot breaks every session in the deployment at
// once, so the prefix check earns its keep more here than anywhere else.
func (s *Store) SetShared(ctx context.Context, kind, token, actorEmail string) error {
	k, err := s.SharedKind(kind)
	if err != nil {
		return err
	}
	if err := ValidateToken(k, token); err != nil {
		return err
	}
	envKey, normalized := k.EnvKey, strings.TrimSpace(token)

	annotations := map[string]string{
		AnnotationSharedSetBy: actorEmail,
		AnnotationSharedSetAt: time.Now().UTC().Format(time.RFC3339),
	}

	existing, err := s.sharedSecret(ctx)
	if err != nil {
		return err
	}
	if existing == nil {
		desired := &corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{
				Name:      SharedSecretName,
				Namespace: s.namespace,
				Labels: map[string]string{
					LabelManagedBy: ManagedByGateway,
				},
				Annotations: annotations,
			},
			Type: corev1.SecretTypeOpaque,
			Data: map[string][]byte{envKey: []byte(normalized)},
		}
		if err := s.k8s.Create(ctx, desired); err != nil {
			if !kerrors.IsAlreadyExists(err) {
				return fmt.Errorf("usercreds: create shared credential secret: %w", err)
			}
			// Lost a race with a concurrent write; fall through to update.
			if existing, err = s.sharedSecret(ctx); err != nil || existing == nil {
				return fmt.Errorf("usercreds: refresh shared credential secret: %w", err)
			}
		} else {
			return nil
		}
	}

	if existing.Labels == nil {
		existing.Labels = map[string]string{}
	}
	existing.Labels[LabelManagedBy] = ManagedByGateway
	if existing.Annotations == nil {
		existing.Annotations = map[string]string{}
	}
	maps.Copy(existing.Annotations, annotations)
	existing.Type = corev1.SecretTypeOpaque
	if existing.Data == nil {
		existing.Data = map[string][]byte{}
	}
	existing.Data[envKey] = []byte(normalized)
	existing.StringData = nil

	if err := s.k8s.Update(ctx, existing); err != nil {
		return fmt.Errorf("usercreds: update shared credential secret: %w", err)
	}
	return nil
}

// DeleteShared removes a shared credential. Removing the last one deletes the
// Secret so SharedStatus stops reporting a stale presence, matching Delete's
// behaviour on the per-user Secret. Absent is not an error.
func (s *Store) DeleteShared(ctx context.Context, kind string) error {
	k, err := s.Kind(kind)
	if err != nil {
		return err
	}
	secret, err := s.sharedSecret(ctx)
	if err != nil || secret == nil {
		return err
	}
	if _, ok := secret.Data[k.EnvKey]; !ok {
		return nil
	}
	delete(secret.Data, k.EnvKey)
	if len(secret.Data) == 0 {
		if err := s.k8s.Delete(ctx, secret); err != nil && !kerrors.IsNotFound(err) {
			return fmt.Errorf("usercreds: delete shared credential secret: %w", err)
		}
		return nil
	}
	if err := s.k8s.Update(ctx, secret); err != nil {
		return fmt.Errorf("usercreds: update shared credential secret: %w", err)
	}
	return nil
}

// AgentKeyRef resolves the one key of kind a vessel owned by userID mounts (core's agents.KeyStore): their
// own, else the deployment's shared one on a sharable kind. Two refs would make list order pick the payer.
func (s *Store) AgentKeyRef(ctx context.Context, kind, userID string) (poseidonv1alpha1.CredentialRef, bool, error) {
	k, err := s.Kind(kind)
	if err != nil {
		return poseidonv1alpha1.CredentialRef{}, false, fmt.Errorf("usercreds: %q is not a key kind a vessel mounts", kind)
	}
	secret, ok, err := s.userSecret(ctx, userID)
	if err != nil {
		return poseidonv1alpha1.CredentialRef{}, false, err
	}
	if ok && len(secret.Data[k.EnvKey]) > 0 {
		return keyRef(secret.Name, k.EnvKey), true, nil
	}
	if !k.Sharable {
		return poseidonv1alpha1.CredentialRef{}, false, nil
	}
	shared, err := s.sharedSecret(ctx)
	if err != nil || shared == nil || len(shared.Data[k.EnvKey]) == 0 {
		return poseidonv1alpha1.CredentialRef{}, false, err
	}
	return keyRef(SharedSecretName, k.EnvKey), true, nil
}

// keyRef mounts one Secret's key and nothing else, so a model backend's ref never drags the owner's other
// credentials in behind it.
func keyRef(secretName, envKey string) poseidonv1alpha1.CredentialRef {
	return poseidonv1alpha1.CredentialRef{SecretRef: secretName, EnvMapping: map[string]string{envKey: envKey}}
}

// MergeCredentialRef appends ref to refs, replacing any existing entry for the same Secret rather than
// adding a second one: one Secret mounted twice with different EnvMappings drops one of the two mounts.
func MergeCredentialRef(refs []poseidonv1alpha1.CredentialRef, ref poseidonv1alpha1.CredentialRef) []poseidonv1alpha1.CredentialRef {
	if ref.SecretRef == "" {
		return refs
	}
	for i := range refs {
		if refs[i].SecretRef != ref.SecretRef {
			continue
		}
		merged := make(map[string]string, len(refs[i].EnvMapping)+len(ref.EnvMapping))
		maps.Copy(merged, refs[i].EnvMapping)
		maps.Copy(merged, ref.EnvMapping)
		refs[i].EnvMapping = merged
		return refs
	}
	return append(refs, ref)
}

// SharedKind is the sharable kind named raw: ErrUnknownKind for an undeclared one, ErrNotSharable for a
// personal-only one, so a shared-credential route answers 400 rather than writing it.
func (s *Store) SharedKind(raw string) (moduleapi.CredentialKind, error) {
	k, err := s.Kind(raw)
	if err != nil {
		return k, err
	}
	if !k.Sharable {
		return moduleapi.CredentialKind{}, fmt.Errorf("%w: %q", ErrNotSharable, raw)
	}
	return k, nil
}

package usercreds

import (
	"context"
	"errors"
	"fmt"

	corev1 "k8s.io/api/core/v1"
	kerrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// mutateSecretAttempts bounds the optimistic-concurrency retry: edits are read-modify-write over a
// shared Secret, and losing that race silently drops the edit.
const mutateSecretAttempts = 3

// errNoChange stops mutateSecret without writing when the Secret already holds the desired state.
var errNoChange = errors.New("usercreds: no change")

// mutateSecret applies mutate to userID's credential Secret, creating it if absent, and retries on a
// conflict; a Secret left with no data is deleted so Status never reports a stale presence.
func (s *Store) mutateSecret(ctx context.Context, userID string, mutate func(*corev1.Secret) error) error {
	name := SecretName(userID)
	var lastErr error
	for range mutateSecretAttempts {
		var secret corev1.Secret
		exists := true
		err := s.k8s.Get(ctx, client.ObjectKey{Namespace: s.namespace, Name: name}, &secret)
		switch {
		case err == nil:
			if secret.Labels[LabelUserID] != userID {
				return fmt.Errorf("usercreds: secret %s belongs to another person", name)
			}
		case kerrors.IsNotFound(err):
			exists = false
			secret = corev1.Secret{
				ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: s.namespace},
				Type:       corev1.SecretTypeOpaque,
			}
		default:
			return fmt.Errorf("loading user credential secret: %w", err)
		}
		if secret.Data == nil {
			secret.Data = map[string][]byte{}
		}
		if secret.Labels == nil {
			secret.Labels = map[string]string{}
		}
		secret.Labels[LabelManagedBy] = ManagedByGateway
		secret.Labels[LabelUserID] = userID

		if err := mutate(&secret); err != nil {
			if errors.Is(err, errNoChange) {
				return nil
			}
			return err
		}
		// StringData overrides Data server-side; clear it so Data mutations win.
		secret.StringData = nil

		switch {
		case !exists && len(secret.Data) == 0:
			return nil
		case !exists:
			err = s.k8s.Create(ctx, &secret)
		case len(secret.Data) == 0:
			var opts []client.DeleteOption
			if secret.ResourceVersion != "" {
				opts = append(opts, client.Preconditions{ResourceVersion: &secret.ResourceVersion})
			}
			err = s.k8s.Delete(ctx, &secret, opts...)
			if kerrors.IsNotFound(err) {
				return nil
			}
		default:
			err = s.k8s.Update(ctx, &secret)
		}
		if err == nil {
			return nil
		}
		if !kerrors.IsConflict(err) && !kerrors.IsAlreadyExists(err) {
			return fmt.Errorf("writing user credential secret: %w", err)
		}
		lastErr = err
	}
	return fmt.Errorf("writing user credential secret: %w", lastErr)
}

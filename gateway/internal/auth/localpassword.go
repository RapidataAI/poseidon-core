package auth

import (
	"context"
	"fmt"

	corev1 "k8s.io/api/core/v1"
	kerrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// LocalPasswordSecret holds the generated local admin password in the gateway's namespace,
// under the same key the chart's gateway.localAuth.passwordSecretKey defaults to.
const (
	LocalPasswordSecret = "poseidon-local-auth"
	LocalPasswordKey    = "POSEIDON_LOCAL_AUTH_PASSWORD"
)

// LoadOrCreateLocalPassword returns the password in LocalPasswordSecret, creating the Secret with
// a fresh one first if it is absent; replicas racing on first boot all read the winner's.
func LoadOrCreateLocalPassword(ctx context.Context, c client.Client, namespace string) (string, error) {
	key := client.ObjectKey{Namespace: namespace, Name: LocalPasswordSecret}
	var sec corev1.Secret
	err := c.Get(ctx, key, &sec)
	if kerrors.IsNotFound(err) {
		password, gerr := randomURLSafe(18)
		if gerr != nil {
			return "", fmt.Errorf("generating local auth password: %w", gerr)
		}
		sec = corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{
				Name: key.Name, Namespace: namespace,
				Labels: map[string]string{"app.kubernetes.io/part-of": "poseidon", "app.kubernetes.io/component": "gateway"},
			},
			Type: corev1.SecretTypeOpaque,
			Data: map[string][]byte{LocalPasswordKey: []byte(password)},
		}
		err = c.Create(ctx, &sec)
		if kerrors.IsAlreadyExists(err) {
			err = c.Get(ctx, key, &sec)
		}
	}
	if err != nil {
		return "", fmt.Errorf("local auth password Secret %s/%s: %w", namespace, key.Name, err)
	}
	password := string(sec.Data[LocalPasswordKey])
	if password == "" {
		return "", fmt.Errorf("local auth password Secret %s/%s has no %s key", namespace, key.Name, LocalPasswordKey)
	}
	return password, nil
}

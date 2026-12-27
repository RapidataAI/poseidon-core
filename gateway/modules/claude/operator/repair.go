package operator

import (
	"context"
	"fmt"
	"maps"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/errors"
	"sigs.k8s.io/controller-runtime/pkg/client"
	logf "sigs.k8s.io/controller-runtime/pkg/log"

	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"
	"github.com/RapidataAI/poseidon-core/gateway/modules/claude/claudecred"
)

// RepairCredentialRef re-points a Vessel's per-user Claude ref whose pinned token is gone at the owner's default
// token, and reports whether it updated the spec. A live pin is never moved; an empty list is left alone.
func RepairCredentialRef(ctx context.Context, c client.Client, vessel *poseidonv1alpha1.Vessel) (bool, error) {
	log := logf.FromContext(ctx)

	idx := claudecred.UserRefIndex(vessel.Spec.CredentialRefs)
	if idx < 0 {
		return false, nil
	}
	ref := vessel.Spec.CredentialRefs[idx]
	pinned := claudecred.PinnedKey(vessel.Spec.CredentialRefs)

	var secret corev1.Secret
	key := client.ObjectKey{Namespace: vessel.Namespace, Name: ref.SecretRef}
	if err := c.Get(ctx, key, &secret); err != nil {
		if errors.IsNotFound(err) {
			log.Info("user credential secret missing, leaving credential ref alone",
				"vessel", vessel.Name, "secret", ref.SecretRef)
			return false, nil
		}
		return false, fmt.Errorf("getting user credential secret %s: %w", ref.SecretRef, err)
	}

	token, redrawn, ok := claudecred.Resolve(secret.Data, pinned)
	if !ok {
		log.Info("user has no claude token, cannot repair pinned credential",
			"vessel", vessel.Name, "secret", ref.SecretRef, "pinnedKey", pinned)
		return false, nil
	}
	if !redrawn {
		return false, nil
	}

	log.Info("pinned claude token is gone, mounting the owner's default",
		"vessel", vessel.Name, "secret", ref.SecretRef,
		"pinnedKey", pinned, "newKey", token.DataKey(), "mode", token.Mode)

	cloned := maps.Clone(ref.EnvMapping)
	if cloned == nil {
		cloned = map[string]string{}
	}
	maps.DeleteFunc(cloned, func(_, env string) bool {
		return env == claudecred.OAuthEnvKey || env == claudecred.APIKeyEnvKey
	})
	cloned[token.DataKey()] = token.EnvKey()
	vessel.Spec.CredentialRefs[idx].EnvMapping = cloned
	if err := c.Update(ctx, vessel); err != nil {
		return false, fmt.Errorf("repairing claude credential ref: %w", err)
	}
	return true, nil
}

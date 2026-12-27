package openrouter

import (
	"context"
	"strings"

	"sigs.k8s.io/controller-runtime/pkg/client"

	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"
	"github.com/RapidataAI/poseidon-core/gateway/modules/openrouter/operator"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
	"github.com/RapidataAI/poseidon-core/pkg/openrouterapi"
)

// logins names the OpenRouter key a vessel mounts: a person's own, or the deployment's shared one.
type logins struct {
	cluster   moduleapi.Cluster
	keys      moduleapi.PersonCredentials
	users     moduleapi.Users
	endpoints []Endpoint
}

func (l logins) read(ctx context.Context, _ moduleapi.Viewer, lv moduleapi.LoginVessel) ([]moduleapi.Login, error) {
	var v poseidonv1alpha1.Vessel
	key := client.ObjectKey{Namespace: l.cluster.SessionsNamespace(), Name: lv.Name}
	if err := l.cluster.Client().Get(ctx, key, &v); err != nil {
		return nil, err
	}
	for _, ref := range v.Spec.CredentialRefs {
		for _, env := range ref.EnvMapping {
			if env != openrouterapi.KeyEnv {
				continue
			}
			row := moduleapi.Login{Provider: "OpenRouter", Account: "Shared key", Mode: "shared", Main: l.spends(lv.Sel)}
			owner, _, personal, err := l.keys.BySecret(ctx, ref.SecretRef)
			if err != nil {
				return nil, err
			}
			if personal {
				row.Account, row.Mode = "Personal key", "personal"
				if found, err := l.users.ByID(ctx, []string{owner}); err == nil && found[owner].Email != "" {
					row.Account = found[owner].Email
				}
			}
			return []moduleapi.Login{row}, nil
		}
	}
	return nil, nil
}

// spends reports whether a vessel on sel runs its model on the OpenRouter key rather than only its tools.
func (l logins) spends(sel moduleapi.AgentSelection) bool {
	if strings.HasPrefix(sel.Model, openrouterapi.ModelPrefix) {
		return true
	}
	_, _, onEndpoint := endpointFor(l.endpoints, sel.Model)
	return sel.Harness == operator.OpenCodeID && sel.Model == "" && len(l.endpoints) == 0 && !onEndpoint
}

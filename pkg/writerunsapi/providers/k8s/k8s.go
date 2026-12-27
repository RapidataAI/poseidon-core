// Package k8s provides the k8s:rollout write-run capability backed by a mounted kubeconfig secret.
package k8s

import "github.com/RapidataAI/poseidon-core/pkg/writerunsapi"

// CapRollout grants rollout/restart/scale access using a narrowly-scoped kubeconfig.
const CapRollout = "k8s:rollout"

// Definition describes the k8s:rollout capability.
var Definition = writerunsapi.Definition{
	Name:      CapRollout,
	Scope:     writerunsapi.ScopeNone,
	Phase:     1,
	Summary:   "restart/scale a Deployment, delete a Pod, patch a KEDA target",
	NeverDoes: "read Secrets, exec, touch RBAC or CRDs",
	EnvKeys:   []string{"POSEIDON_RUN_KUBECONFIG"},
}

// New returns the k8s:rollout capability provider.
func New(getenv func(string) string) writerunsapi.Provider {
	return writerunsapi.NewStaticProvider(getenv, Definition)
}

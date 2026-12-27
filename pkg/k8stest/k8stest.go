// Package k8stest provides fake Kubernetes clients wired with core Kubernetes and
// Poseidon CRD schemes for unit tests. Status subresources stay opt-in via NewBuilder
// so callers keep exact controller-runtime Update semantics.
package k8stest

import (
	"k8s.io/apimachinery/pkg/runtime"
	utilruntime "k8s.io/apimachinery/pkg/util/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"
)

// NewScheme returns a fresh Scheme registered with client-go core types and Poseidon CRDs.
func NewScheme() *runtime.Scheme {
	s := runtime.NewScheme()
	utilruntime.Must(clientgoscheme.AddToScheme(s))
	utilruntime.Must(poseidonv1alpha1.AddToScheme(s))
	return s
}

// NewBuilder returns a fake client builder pre-wired with NewScheme and objs.
// Callers needing status subresources opt in explicitly with WithStatusSubresource.
func NewBuilder(objs ...client.Object) *fake.ClientBuilder {
	return fake.NewClientBuilder().WithScheme(NewScheme()).WithObjects(objs...)
}

// NewClient returns a fake client pre-wired with NewScheme and objs.
func NewClient(objs ...client.Object) client.Client {
	return NewBuilder(objs...).Build()
}

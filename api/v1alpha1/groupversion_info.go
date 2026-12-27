/*
Copyright 2026 Rapidata AG.
SPDX-License-Identifier: MIT
*/

// Package v1alpha1 contains API Schema definitions for the poseidon v1alpha1 API group.
// +kubebuilder:object:generate=true
// +groupName=poseidon.codes
package v1alpha1

import (
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

var (
	// SchemeGroupVersion is group version used to register these objects.
	// This name is used by applyconfiguration generators (e.g. controller-gen).
	SchemeGroupVersion = schema.GroupVersion{Group: "poseidon.codes", Version: "v1alpha1"}

	// GroupVersion is an alias for SchemeGroupVersion, for backward compatibility.
	GroupVersion = SchemeGroupVersion

	// SchemeBuilder is used to add go types to the GroupVersionKind scheme.
	SchemeBuilder = &runtime.SchemeBuilder{}

	// AddToScheme adds the types in this group-version to the given scheme.
	AddToScheme = SchemeBuilder.AddToScheme
)

// addKnownTypes queues objects for registration under SchemeGroupVersion.
// Registration is deferred until AddToScheme runs, so call it from an init.
func addKnownTypes(objects ...runtime.Object) {
	SchemeBuilder.Register(func(s *runtime.Scheme) error {
		s.AddKnownTypes(SchemeGroupVersion, objects...)
		metav1.AddToGroupVersion(s, SchemeGroupVersion)
		return nil
	})
}

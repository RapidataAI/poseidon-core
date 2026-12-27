/*
Copyright 2026 Rapidata AG.
SPDX-License-Identifier: MIT
*/

package v1alpha1

import (
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// PoseidonRoleSpec is what a role may do: each rule grants its permissions, on its resources or on all.
type PoseidonRoleSpec struct {
	// +kubebuilder:validation:MinItems=1
	// +kubebuilder:validation:MaxItems=200
	Rules []RoleRule `json:"rules"`
}

// RoleRule grants Permissions ("<module>.<name>", or "<module>.*") on Resources, or on every resource when empty.
type RoleRule struct {
	// +kubebuilder:validation:MinItems=1
	// +kubebuilder:validation:MaxItems=100
	// +kubebuilder:validation:items:Pattern=`^[a-z][a-z0-9-]*\.([a-z][a-z0-9-]*|\*)$`
	Permissions []string `json:"permissions"`
	// +optional
	// +kubebuilder:validation:MaxItems=100
	// +kubebuilder:validation:items:MinLength=1
	Resources []string `json:"resources,omitempty"`
}

// AccessStatus is whether the gateway accepted a role or binding; one that is not Ready grants nothing.
type AccessStatus struct {
	// +optional
	// +listType=map
	// +listMapKey=type
	Conditions []metav1.Condition `json:"conditions,omitempty"`
}

// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:resource:shortName=prole
// +kubebuilder:printcolumn:name="Ready",type=string,JSONPath=`.status.conditions[?(@.type=="Ready")].status`
// +kubebuilder:printcolumn:name="Age",type=date,JSONPath=`.metadata.creationTimestamp`

// PoseidonRole is a named set of permissions, held through a PoseidonRoleBinding.
type PoseidonRole struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	Spec   PoseidonRoleSpec `json:"spec"`
	Status AccessStatus     `json:"status,omitempty"`
}

// +kubebuilder:object:root=true

// PoseidonRoleList contains a list of PoseidonRole.
type PoseidonRoleList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []PoseidonRole `json:"items"`
}

// PoseidonRoleBindingSpec gives RoleRef to its subjects.
type PoseidonRoleBindingSpec struct {
	// RoleRef names a PoseidonRole in the same namespace, or the built-in admin, member or viewer.
	// +kubebuilder:validation:MinLength=1
	RoleRef string `json:"roleRef"`
	// +kubebuilder:validation:MinItems=1
	// +kubebuilder:validation:MaxItems=200
	Subjects []Subject `json:"subjects"`
}

// Subject is a person by email (User) or a value of the identity provider's groups claim (Group).
type Subject struct {
	// +kubebuilder:validation:Enum=User;Group
	Kind string `json:"kind"`
	// +kubebuilder:validation:MinLength=1
	Name string `json:"name"`
}

// The subject kinds a binding names.
const (
	SubjectUser  = "User"
	SubjectGroup = "Group"
)

// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:resource:shortName=prb
// +kubebuilder:printcolumn:name="Role",type=string,JSONPath=`.spec.roleRef`
// +kubebuilder:printcolumn:name="Ready",type=string,JSONPath=`.status.conditions[?(@.type=="Ready")].status`
// +kubebuilder:printcolumn:name="Age",type=date,JSONPath=`.metadata.creationTimestamp`

// PoseidonRoleBinding gives a role to people and identity-provider groups.
type PoseidonRoleBinding struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	Spec   PoseidonRoleBindingSpec `json:"spec"`
	Status AccessStatus            `json:"status,omitempty"`
}

// +kubebuilder:object:root=true

// PoseidonRoleBindingList contains a list of PoseidonRoleBinding.
type PoseidonRoleBindingList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []PoseidonRoleBinding `json:"items"`
}

func init() {
	addKnownTypes(&PoseidonRole{}, &PoseidonRoleList{}, &PoseidonRoleBinding{}, &PoseidonRoleBindingList{})
}

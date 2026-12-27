package controller

import (
	"github.com/RapidataAI/poseidon-core/pkg/podlayout"
	"github.com/RapidataAI/poseidon-core/pkg/vesselspec"
)

// Value of app.kubernetes.io/name on every pod, Service and NetworkPolicy
// selector that must match an interactive or CLI vessel pod.
const appNameSession = "poseidon-session"

// The label keys this operator stamps on and selects objects by. A typo in one
// hand-written copy silently orphans an object from its selector.
const (
	appNameLabel   = podlayout.AppNameLabel
	managedByLabel = "app.kubernetes.io/managed-by"
	vesselLabel    = vesselspec.LabelVessel

	// The only value managedByLabel ever takes; metrics.go selects on it.
	managedByPoseidon = "poseidon"
)

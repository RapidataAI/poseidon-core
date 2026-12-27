/*
Copyright 2026 Rapidata AG.
SPDX-License-Identifier: MIT
*/

package v1alpha1

import (
	"time"

	"github.com/RapidataAI/poseidon-core/pkg/ids"
)

// ReadCreationTime is when the vessel was minted, read from its name: re-creating the CR resets
// creationTimestamp, while the name keeps its first instant.
func (v *Vessel) ReadCreationTime() time.Time {
	if ids.IsVessel(v.Name) {
		t, _ := ids.Time(v.Name)
		return t
	}
	return v.CreationTimestamp.Time
}

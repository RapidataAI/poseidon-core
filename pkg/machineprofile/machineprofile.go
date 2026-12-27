// Package machineprofile is the table of opt-in vessel machine shapes the chart
// configures (POSEIDON_VESSEL_MACHINE_PROFILES), shared by the operator, which
// builds pods from it, and the gateway, which validates and lists it.
package machineprofile

import (
	"encoding/json"
	"fmt"
	"strings"

	corev1 "k8s.io/api/core/v1"
)

// Standard is the built-in profile: the operator's own resources and the
// vessel-pool scheduling. It cannot be redefined, so its pods never change.
const Standard = "standard"

// EnvVar carries the JSON profile table to both binaries.
const EnvVar = "POSEIDON_VESSEL_MACHINE_PROFILES"

// Profile is one non-standard machine shape.
type Profile struct {
	Name  string `json:"name"`
	Label string `json:"label,omitempty"`
	// Switchable profiles may be swapped for one another on a live session;
	// they must share a disk type, since the session PVC follows the vessel.
	Switchable   bool                        `json:"switchable,omitempty"`
	Resources    corev1.ResourceRequirements `json:"resources"`
	NodeSelector map[string]string           `json:"nodeSelector,omitempty"`
	Tolerations  []corev1.Toleration         `json:"tolerations,omitempty"`
	// StorageClass is the class of a new session PVC; empty uses the
	// deployment's session class.
	StorageClass string `json:"storageClass,omitempty"`
}

// Set is the configured profiles. The zero value holds only standard.
type Set struct {
	profiles []Profile
}

// Parse decodes the chart's JSON array. Blank is no extra profiles; malformed
// input is an error so a typo can't put sessions on the wrong machine.
func Parse(raw string) (Set, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" || raw == "null" {
		return Set{}, nil
	}
	var ps []Profile
	if err := json.Unmarshal([]byte(raw), &ps); err != nil {
		return Set{}, fmt.Errorf("%s: %w", EnvVar, err)
	}
	seen := map[string]bool{}
	for i := range ps {
		p := &ps[i]
		p.Name = strings.TrimSpace(p.Name)
		switch {
		case p.Name == "":
			return Set{}, fmt.Errorf("%s: profile %d has no name", EnvVar, i)
		case p.Name == Standard:
			return Set{}, fmt.Errorf("%s: %q is built in and cannot be redefined", EnvVar, Standard)
		case seen[p.Name]:
			return Set{}, fmt.Errorf("%s: duplicate profile %q", EnvVar, p.Name)
		}
		seen[p.Name] = true
		if p.Label == "" {
			p.Label = p.Name
		}
	}
	return Set{profiles: ps}, nil
}

// Normalize maps the empty name to standard.
func Normalize(name string) string {
	if name = strings.TrimSpace(name); name == "" {
		return Standard
	}
	return name
}

// IsStandard reports whether name selects the built-in profile.
func IsStandard(name string) bool { return Normalize(name) == Standard }

// Lookup returns a configured non-standard profile.
func (s Set) Lookup(name string) (Profile, bool) {
	name = Normalize(name)
	for _, p := range s.profiles {
		if p.Name == name {
			return p, true
		}
	}
	return Profile{}, false
}

// Known reports whether name is standard or a configured profile.
func (s Set) Known(name string) bool {
	if IsStandard(name) {
		return true
	}
	_, ok := s.Lookup(name)
	return ok
}

// Switchable reports whether name may be swapped on a live session.
func (s Set) Switchable(name string) bool {
	if IsStandard(name) {
		return true
	}
	p, ok := s.Lookup(name)
	return ok && p.Switchable
}

// CanSwitch reports whether a live session may move from one profile to another.
func (s Set) CanSwitch(from, to string) bool {
	return Normalize(from) != Normalize(to) && s.Switchable(from) && s.Switchable(to)
}

// Option is the public face of a profile the dashboard lists.
type Option struct {
	Name       string `json:"name"`
	Label      string `json:"label"`
	Switchable bool   `json:"switchable"`
}

// Options lists standard first, then the configured profiles in chart order.
func (s Set) Options() []Option {
	out := make([]Option, 0, 1+len(s.profiles))
	out = append(out, Option{Name: Standard, Label: "Standard", Switchable: true})
	for _, p := range s.profiles {
		out = append(out, Option{Name: p.Name, Label: p.Label, Switchable: p.Switchable})
	}
	return out
}

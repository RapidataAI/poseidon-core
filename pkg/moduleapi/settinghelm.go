package moduleapi

import (
	"errors"
	"fmt"
	"regexp"
)

// SecretRef is where a setting's value lies in a Kubernetes Secret the module's values name. Name and KeyPath are
// paths under modules.<id>, as Setting.Helm is. While Name is unset, the variable is too.
type SecretRef struct {
	// Name is the path that holds the Secret's name.
	Name string `json:"name"`
	// Key is the key in the Secret, or KeyPath the path that holds it: one of the two. The render fails while Name is
	// set and KeyPath is not.
	Key     string `json:"key,omitempty"`
	KeyPath string `json:"keyPath,omitempty"`
	// Optional starts the gateway without the value while the Secret or its key is missing.
	Optional bool `json:"optional,omitempty"`
}

// HelmSetting is one variable core's chart renders from modules.<id>, as a source's helm/module-settings.yaml lists it.
type HelmSetting struct {
	Path      string      `json:"path,omitempty"`
	Kind      SettingKind `json:"kind"`
	Min       string      `json:"min,omitempty"`
	Max       string      `json:"max,omitempty"`
	SecretRef *SecretRef  `json:"secretRef,omitempty"`
}

// HelmSettings are the settings core's chart renders, by variable: those with a Helm path or a SecretRef.
func (m Manifest) HelmSettings() map[string]HelmSetting {
	out := map[string]HelmSetting{}
	for _, s := range m.Settings {
		if s.InHelm() {
			out[s.Env] = HelmSetting{Path: s.Helm, Kind: s.Kind, Min: s.Min, Max: s.Max, SecretRef: s.SecretRef}
		}
	}
	return out
}

// Agrees reports whether another module may declare the same variable as o: alike in everything but Helm and
// SecretRef, which one of them may leave out.
func (s Setting) Agrees(o Setting) bool {
	if s.InHelm() && o.InHelm() && (s.Helm != o.Helm || !samePointee(s.SecretRef, o.SecretRef)) {
		return false
	}
	s.Helm, s.SecretRef, o.Helm, o.SecretRef = "", nil, "", nil
	return s == o
}

func samePointee(a, b *SecretRef) bool { return a == b || a != nil && b != nil && *a == *b }

// InHelm reports whether core's chart renders s from the module's values.
func (s Setting) InHelm() bool { return s.Helm != "" || s.SecretRef != nil }

var helmPathPattern = regexp.MustCompile(`^[a-z][A-Za-z0-9]*(\.[a-z][A-Za-z0-9]*)*$`)

func (s Setting) validateHelm(computed bool) error {
	r := s.SecretRef
	switch {
	case !s.InHelm():
		return nil
	case computed:
		return errors.New("a computed name has no Helm path or SecretRef; render it in the module's hooks.yaml")
	case s.Helm != "" && r != nil:
		return errors.New("two sources of one value: name a Helm path or a SecretRef")
	case s.Secret && r == nil:
		return errors.New("a secret comes from a SecretRef, never from the values")
	case r != nil && (r.Key == "") == (r.KeyPath == ""):
		return errors.New("a SecretRef needs a Key or a KeyPath, not both")
	}
	paths := []string{s.Helm}
	if r != nil {
		paths = []string{r.Name}
		if r.KeyPath != "" {
			paths = append(paths, r.KeyPath)
		}
	}
	for _, p := range paths {
		if !helmPathPattern.MatchString(p) {
			return fmt.Errorf("%q is not a path under modules.<id>, like quotas.maxPerPerson", p)
		}
	}
	return nil
}
